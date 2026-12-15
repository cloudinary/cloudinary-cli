package welcome

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Usage is the plan and usage of a cloud, from the Admin API usage operation (GET
// /v1_1/<cloud>/usage) or the cache of its last good answer. Every field is optional.
type Usage struct {
	// Plan is the plan's name, printable ASCII only, at most maxPlan characters.
	Plan string `json:"plan,omitempty"`
	// CreditsUsed, CreditsLimit and CreditsPercent are credits.usage, credits.limit and
	// credits.used_percent.
	CreditsUsed    *float64 `json:"credits_used,omitempty"`
	CreditsLimit   *float64 `json:"credits_limit,omitempty"`
	CreditsPercent *float64 `json:"credits_percent,omitempty"`
	// StorageBytes and BandwidthBytes are storage.usage and bandwidth.usage, in bytes.
	StorageBytes   *float64 `json:"storage_bytes,omitempty"`
	BandwidthBytes *float64 `json:"bandwidth_bytes,omitempty"`
	// Stale marks an old answer from the cache, shown because a new one could not be had; Age
	// is how long ago it was fetched.
	Stale bool          `json:"-"`
	Age   time.Duration `json:"-"`
}

// UsageBudget is the one deadline of the whole usage lookup: the keychain read, when the
// configuration needs one, and the request.
const UsageBudget = 1200 * time.Millisecond

// UsageFresh is how long a cached answer is used with no request.
const UsageFresh = time.Hour

// maxPlan is the most characters of a plan's name kept.
const maxPlan = 30

// maxCredits and maxBytes bound the numbers kept: anything larger, negative or not finite is
// dropped, so a line never grows past what fits.
const (
	maxCredits = 1e9
	maxBytes   = 1 << 62
)

// maxCachedClouds is how many clouds the cache keeps; the oldest answers go first.
const maxCachedClouds = 16

// usable reports whether u has anything to show.
func (u Usage) usable() bool {
	return u.Plan != "" || u.CreditsUsed != nil || u.StorageBytes != nil || u.BandwidthBytes != nil
}

// clean drops what the screen must not show: characters other than printable ASCII in the
// plan, and numbers out of range.
func (u Usage) clean() Usage {
	u.Plan = cleanPlan(u.Plan)
	u.CreditsUsed = inRange(u.CreditsUsed, maxCredits)
	u.CreditsLimit = inRange(u.CreditsLimit, maxCredits)
	u.CreditsPercent = inRange(u.CreditsPercent, maxCredits)
	u.StorageBytes = inRange(u.StorageBytes, maxBytes)
	u.BandwidthBytes = inRange(u.BandwidthBytes, maxBytes)
	if u.CreditsUsed == nil {
		u.CreditsLimit, u.CreditsPercent = nil, nil
	}
	return u
}

// cleanPlan keeps the printable ASCII of s, runs of spaces as one, at most maxPlan characters.
func cleanPlan(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			r = ' '
		}
		b.WriteRune(r)
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if len(out) > maxPlan {
		out = strings.TrimSpace(out[:maxPlan])
	}
	return out
}

// inRange returns f when it is a finite number from 0 to limit, else nil.
func inRange(f *float64, limit float64) *float64 {
	if f == nil || math.IsNaN(*f) || math.IsInf(*f, 0) || *f < 0 || *f > limit {
		return nil
	}
	v := *f
	return &v
}

// ParseUsage reads the plan and usage from the body of a usage answer, leniently: undeclared
// fields are ignored, and a field of the wrong type is left out. It reports false when the
// body is not a JSON object or has nothing to show.
func ParseUsage(body []byte) (Usage, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return Usage{}, false
	}
	var u Usage
	_ = json.Unmarshal(doc["plan"], &u.Plan)
	type resource struct {
		Usage       *float64 `json:"usage"`
		Limit       *float64 `json:"limit"`
		UsedPercent *float64 `json:"used_percent"`
	}
	field := func(name string) resource {
		var r resource
		if raw, ok := doc[name]; ok && json.Unmarshal(raw, &r) != nil {
			// A field of the wrong type somewhere in it: take each number that reads.
			var m map[string]json.RawMessage
			_ = json.Unmarshal(raw, &m)
			num := func(key string) *float64 {
				var f float64
				if json.Unmarshal(m[key], &f) != nil {
					return nil
				}
				return &f
			}
			r = resource{Usage: num("usage"), Limit: num("limit"), UsedPercent: num("used_percent")}
		}
		return r
	}
	credits := field("credits")
	u.CreditsUsed, u.CreditsLimit, u.CreditsPercent = credits.Usage, credits.Limit, credits.UsedPercent
	u.StorageBytes = field("storage").Usage
	u.BandwidthBytes = field("bandwidth").Usage
	u = u.clean()
	return u, u.usable()
}

// usageLines is the usage line for u: "<plan> plan · <used> of <limit> credits used (<n>%)"
// when there are credits, else the plan with storage and bandwidth, else the plan alone,
// followed by " (as of <time> ago)" for an old answer. A line that would pass inner columns
// breaks before a separator. None for nil or nothing to show.
func usageLines(g glyphs, inner int, u *Usage) []string {
	if u == nil {
		return nil
	}
	c := u.clean()
	var parts []string
	if c.Plan != "" {
		plan := c.Plan
		if l := strings.ToLower(plan); l != "plan" && !strings.HasSuffix(l, " plan") {
			plan += " plan"
		}
		parts = append(parts, plan)
	}
	switch {
	case c.CreditsUsed != nil:
		part := number(*c.CreditsUsed) + " credits used"
		if c.CreditsLimit != nil && *c.CreditsLimit > 0 {
			part = number(*c.CreditsUsed) + " of " + number(*c.CreditsLimit) + " credits used"
			pct := c.CreditsPercent
			if pct == nil {
				v := *c.CreditsUsed / *c.CreditsLimit * 100
				pct = &v
			}
			part += " (" + number(*pct) + "%)"
		}
		parts = append(parts, part)
	default:
		if c.StorageBytes != nil {
			parts = append(parts, "storage "+binaryBytes(*c.StorageBytes))
		}
		if c.BandwidthBytes != nil {
			parts = append(parts, "bandwidth "+binaryBytes(*c.BandwidthBytes))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	if u.Stale {
		parts[len(parts)-1] += " (as of " + ago(u.Age) + ")"
	}
	sep := " " + g.dot + " "
	var lines []string
	cur := ""
	for _, part := range parts {
		switch {
		case cur == "":
			cur = part
		case cols(cur)+cols(sep)+cols(part) <= inner:
			cur += sep + part
		default:
			lines, cur = append(lines, cur), part
		}
	}
	lines = append(lines, cur)
	for i, l := range lines {
		if cols(l) > inner {
			lines[i] = style.Head(l, inner)
		}
	}
	return lines
}

// number is f rounded to two decimals, without trailing zeros: 25, 0.01, 12.35.
func number(f float64) string {
	s := strconv.FormatFloat(math.Round(f*100)/100, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// binaryBytes is n bytes in binary units to one decimal: 512 B, 100.0 KiB, 2.0 MiB.
func binaryBytes(n float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	if n < 1024 {
		return strconv.FormatFloat(math.Round(n), 'f', 0, 64) + " B"
	}
	i := 0
	for i < len(units)-1 && math.Round(n*10)/10 >= 1024 {
		n /= 1024
		i++
	}
	return strconv.FormatFloat(n, 'f', 1, 64) + " " + units[i]
}

// ago is d as a relative time: just now, 5 minutes ago, 3 hours ago, 2 days ago.
func ago(d time.Duration) string {
	unit := func(n int64, name string) string {
		if n == 1 {
			return "1 " + name + " ago"
		}
		return strconv.FormatInt(n, 10) + " " + name + "s ago"
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return unit(int64(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return unit(int64(d/time.Hour), "hour")
	}
	return unit(int64(d/(24*time.Hour)), "day")
}

// cacheFile is the usage cache, <user cache directory>/cld/welcome/usage.json: the last good
// answer per cloud. It holds only cloud names, plans, the numbers shown and when each was
// fetched: never a key, secret, token or address.
type cacheFile struct {
	Version int                   `json:"version"`
	Clouds  map[string]cacheEntry `json:"clouds"`
}

// cacheEntry is one cloud's last good answer.
type cacheEntry struct {
	Usage
	FetchedAt time.Time `json:"fetched_at"`
}

// cacheVersion is the version of cacheFile; a file of another version is ignored.
const cacheVersion = 1

// readCache reads the cache at path. A missing, unreadable or malformed file, or one of
// another version, is an empty cache, overwritten at the next good answer.
func readCache(path string) cacheFile {
	empty := cacheFile{Version: cacheVersion, Clouds: map[string]cacheEntry{}}
	if path == "" {
		return empty
	}
	b, err := os.ReadFile(path) //nolint:gosec // the user's own cache file
	if err != nil {
		return empty
	}
	var f cacheFile
	if json.Unmarshal(b, &f) != nil || f.Version != cacheVersion || f.Clouds == nil {
		return empty
	}
	return f
}

// writeCache records u as cloud's answer, fetched at, in the cache at path, atomically (a
// temporary file in the same folder, then a rename), mode 0600 in a folder created 0700. Any
// error is ignored: the cache never fails the run.
func writeCache(path string, f cacheFile, cloud string, u Usage, at time.Time) {
	if path == "" || cloud == "" {
		return
	}
	u.Stale, u.Age = false, 0
	f.Version = cacheVersion
	clouds := make(map[string]cacheEntry, len(f.Clouds)+1)
	for k, v := range f.Clouds {
		clouds[k] = v
	}
	clouds[cloud] = cacheEntry{Usage: u.clean(), FetchedAt: at.UTC()}
	for len(clouds) > maxCachedClouds {
		oldest := ""
		for k, v := range clouds {
			if k != cloud && (oldest == "" || v.FetchedAt.Before(clouds[oldest].FetchedAt)) {
				oldest = k
			}
		}
		delete(clouds, oldest)
	}
	f.Clouds = clouds
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if private.MkdirAll(dir) != nil {
		return
	}
	tmp, err := private.CreateTemp(dir, ".usage-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if private.Restrict(tmp) != nil {
		return
	}
	if _, err := tmp.Write(data); err != nil {
		return
	}
	if tmp.Close() != nil {
		return
	}
	if os.Rename(name, path) != nil {
		return
	}
	ok = true
}

// LookupUsage returns the plan and usage of creds' cloud for the welcome screen, or nil.
//
// creds are the run's credentials as CredentialsWithoutSecret resolved them. cachePath is the
// usage cache ("" keeps none). A cached answer under UsageFresh old is used with no request
// and no keychain call. Otherwise the secret is read from the keychain when the configuration
// is saved there, and GET /v1_1/<cloud>/usage is sent through the run's client, both within
// one deadline of budget (UsageBudget when 0) under the run's context: no rate-limit wait, no
// second attempt, no progress and no warning. A good answer is cached. On any failure, an
// older cached answer is returned marked Stale, else nil. It never writes to a stream and
// never prompts.
func LookupUsage(rc *runctx.Context, creds config.Credentials, cachePath string, budget time.Duration) *Usage {
	if creds.CloudName == "" {
		return nil
	}
	if budget <= 0 {
		budget = UsageBudget
	}
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	cache := readCache(cachePath)
	entry, cached := cache.Clouds[creds.CloudName]
	cached = cached && entry.clean().usable()
	if cached {
		if age := now().Sub(entry.FetchedAt); age >= 0 && age < UsageFresh {
			u := entry.clean()
			return &u
		}
	}
	if u, ok := fetchUsage(rc, creds, budget); ok {
		writeCache(cachePath, cache, creds.CloudName, u, now())
		return &u
	}
	if !cached {
		return nil
	}
	u := entry.clean()
	u.Stale, u.Age = true, max(0, now().Sub(entry.FetchedAt))
	return &u
}

// fetchUsage reads the secret if needed and sends GET /v1_1/<cloud>/usage, all within budget.
func fetchUsage(rc *runctx.Context, creds config.Credentials, budget time.Duration) (Usage, bool) {
	ctx, cancel := context.WithTimeout(rc.Context(), budget)
	defer cancel()
	if creds.Keychain != "" {
		if !rc.KeychainUsable() {
			return Usage{}, false
		}
		// The run's keychain: this read shares its deadline with every other of the run.
		secret, err := rc.KeychainStore().Get(ctx, creds.Keychain)
		if err != nil || secret == "" {
			return Usage{}, false
		}
		rc.DeclareSecret(secret)
		creds.APISecret = secret
	}
	if creds.APIKey == "" || creds.APISecret == "" {
		return Usage{}, false
	}
	cl, err := rc.ClientFor(creds)
	if err != nil {
		return Usage{}, false
	}
	// No rate-limit wait and no second attempt: a negative MaxWait refuses even a stated wait
	// of 0 seconds, which MaxWait 0 would take.
	cl.MaxWait = -1
	cl.Warn, cl.Progress = nil, nil
	seg, err := transport.PathSegment(creds.CloudName, false)
	if err != nil {
		return Usage{}, false
	}
	resp, err := cl.Do(ctx, transport.Request{
		Method:  http.MethodGet,
		Path:    "/v1_1/" + seg + "/usage",
		Auth:    transport.AuthBasic,
		Timeout: budget,
	})
	if err != nil || resp.DryRun {
		return Usage{}, false
	}
	u, ok := ParseUsage(resp.Body)
	// A plan that echoes a credential or an address is not shown.
	if p := strings.ToLower(u.Plan); strings.Contains(p, "://") || strings.Contains(p, "@") ||
		strings.Contains(u.Plan, creds.APIKey) || strings.Contains(u.Plan, creds.APISecret) {
		u.Plan = ""
		ok = u.usable()
	}
	return u, ok
}
