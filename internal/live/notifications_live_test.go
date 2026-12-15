package live

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Polling notifications. Opt-in like the rest of the pass (CLD_LIVE=1):
//
//	CLD_LIVE=1 go test ./internal/live/... -run Notifications -count=1 -v
//
// One upload with a background eager transformation and --wait (under 60 seconds); a
// wait that times out (its reads are refused before they are sent, so the timeout does not
// depend on the service's timing) resumed with the printed command; ack of a handle that is no
// longer current; the signature check against the key that signed. Everything is created under
// cld-cli-test/cld-live-<8 hex>/ and deleted. At most notifyBudget requests reach the service,
// counted.

// notifyBudget is the most requests the notifications pass may send.
const notifyBudget = 12

// notifyPrefix is the folder every asset of the notifications pass is created under.
const notifyPrefix = "cld-cli-test/"

func TestLiveNotifications(t *testing.T) {
	c := liveCreds(t)
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	p := &pass{c: c, rec: newRecorder(), prefix: notifyPrefix + "cld-live-" + hex.EncodeToString(b[:]),
		home: filepath.Join(t.TempDir(), "absent-home")}
	p.override = map[string]string{"CLOUDINARY_HOME": p.home, "HOME": p.home, "XDG_CACHE_HOME": t.TempDir(), "CLD_NO_SUMMARY": ""}
	sent := func() int { a, u, d := p.rec.counts(); return a + u + d }
	t.Cleanup(func() {
		t.Logf("requests sent: %d (budget %d)", sent(), notifyBudget)
		if n := sent(); n > notifyBudget {
			t.Errorf("%d requests; the budget is %d", n, notifyBudget)
		}
	})
	t.Cleanup(func() {
		p.rec.set(nil, nil)
		r := p.run("", "api", "assets", "delete-resources-by-public-id", "--resource-type", "image", "--type", "upload",
			"--prefix", p.prefix+"/", "--yes", "--json")
		if r.code != 0 {
			t.Errorf("cleanup failed\n%s", p.show(r))
			return
		}
		obj := p.object(t, r)
		deleted, _ := obj["deleted"].(map[string]any)
		for id, state := range deleted {
			if state != "deleted" {
				t.Errorf("cleanup: %s %v", strings.TrimPrefix(id, p.prefix), state)
			}
		}
		t.Logf("cleanup: %d asset(s) deleted under the prefix", len(deleted))
	})
	dir := t.TempDir()
	fileA, fileB := filepath.Join(dir, "a.png"), filepath.Join(dir, "b.png")
	writeImage(t, fileA, 1)
	writeImage(t, fileB, 2)

	// 1. Upload with one background eager transformation and --wait.
	start := time.Now()
	r := p.run("", "upload", fileA, "--public-id", p.prefix+"/a", "--param", "eager=c_scale,w_10",
		"--param", "eager_async=true", "--wait", "--json")
	took := time.Since(start)
	p.want(t, r, 0)
	recs := p.records(t, r)
	if len(recs) != 1 || recs[0]["wait"] != "complete" || !strings.HasPrefix(fmt.Sprint(recs[0]["batch_id"]), "cld-") ||
		!strings.Contains(fmt.Sprint(recs[0]["eager"]), "c_scale,w_10") {
		t.Fatalf("upload --wait record\n%s", p.show(r))
	}
	t.Logf("upload --wait: complete in %s (want under 60 s); warnings %q", took.Round(100*time.Millisecond), p.c.scrub(fmt.Sprint(r.summary["warnings"])))
	if took > 60*time.Second {
		t.Errorf("upload --wait took %s, over 60 s", took)
	}

	// 2. A wait that runs out: reads are refused before they are sent, so nothing is read and
	// nothing acknowledged; the fix and the next action are the resume command.
	p.rec.set(func(req *http.Request) error {
		if strings.HasPrefix(req.URL.Path, "/v2/notifications/") {
			return errors.New("refused by the test: the wait must run out")
		}
		return nil
	}, nil)
	r = p.run("", "upload", fileB, "--public-id", p.prefix+"/b", "--param", "eager=c_scale,w_12",
		"--param", "eager_async=true", "--wait", "--timeout", "4", "--json")
	p.rec.set(nil, nil)
	p.want(t, r, 9)
	e, _ := r.summary["error"].(map[string]any)
	resume, _ := e["fix"].(string)
	acts, _ := r.summary["next_actions"].([]any)
	if !strings.HasPrefix(resume, "cld notifications receive --batch-id cld-") || !strings.HasSuffix(resume, " --ack") ||
		len(acts) != 1 || acts[0].(map[string]any)["command"] != resume {
		t.Fatalf("timeout summary\n%s", p.show(r))
	}

	// 3. The resume command, run as printed, until the eager notification has been read (each
	// read returns as soon as something is there; at most three).
	words := strings.Fields(resume)[1:]
	var handles []string
	sawEager := false
	states := map[string]int{}
	resumeStart := time.Now()
	for i := 0; i < 3 && !sawEager; i++ {
		r = p.run("", append(words, "--json")...)
		p.want(t, r, 0)
		for _, m := range p.records(t, r) {
			if m["ack"] != "acked" {
				t.Errorf("resume: message not acknowledged\n%s", p.show(r))
			}
			handles = append(handles, fmt.Sprint(m["handle"]))
			states[fmt.Sprint(m["verification"])]++
			n, _ := m["notification"].(map[string]any)
			key, _ := n["signature_key"].(string)
			switch {
			case key == "" || key == p.c.key:
				// The held key signed it: the check must pass.
				if m["verification"] != "verified" {
					t.Errorf("signed with the held key but %v", m["verification"])
				}
			case m["verification"] != "signed with another key":
				t.Errorf("signed with another key but %v", m["verification"])
			}
			sawEager = sawEager || m["type"] == "eager"
		}
	}
	t.Logf("resume: %d message(s) in %s; verification %v", len(handles), time.Since(resumeStart).Round(100*time.Millisecond), states)
	if !sawEager {
		t.Errorf("the resume command did not return the eager notification")
	}

	// 4. Acknowledging a handle already acknowledged: expired, PARTIAL, the item CONFLICT.
	if len(handles) > 0 {
		r = p.run("", "notifications", "ack", handles[0], "--json")
		p.want(t, r, 11)
		if !strings.Contains(r.stdout, `"status":"expired"`) || !strings.Contains(r.stdout, `"CONFLICT"`) {
			t.Errorf("ack of a stale handle\n%s", p.show(r))
		}
	}
}
