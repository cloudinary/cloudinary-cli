package assets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestStop(t *testing.T) {
	wait := 30
	for _, c := range []struct {
		err  error
		also []clierr.Code
		code clierr.Code
		stop bool
	}{
		{nil, nil, "", false},
		{clierr.FromHTTP(429, "", &wait), nil, clierr.RateLimited, true},
		{clierr.FromHTTP(401, "", nil), nil, clierr.AuthInvalid, true},
		{clierr.FromHTTP(403, "", nil), nil, clierr.Forbidden, true},
		{clierr.New(clierr.AuthMissing, ""), nil, clierr.AuthMissing, true},
		{fmt.Errorf("wrapped: %w", clierr.FromHTTP(401, "", nil)), nil, clierr.AuthInvalid, true},
		// A cancellation is not a stop with not-attempted items: Interrupted covers it.
		{fmt.Errorf("request stopped: %w", context.Canceled), nil, "", false},
		{clierr.New(clierr.Cancelled, ""), nil, "", false},
		{clierr.FromHTTP(404, "", nil), nil, "", false},
		{clierr.FromHTTP(500, "", nil), nil, "", false},
		{clierr.New(clierr.Internal, "x"), nil, "", false},
		{clierr.New(clierr.Internal, "x"), []clierr.Code{clierr.Internal}, clierr.Internal, true},
		{clierr.New(clierr.Network, ""), nil, "", false},
		{errors.New("plain"), nil, "", false},
	} {
		e, stop := Stop(c.err, c.also...)
		if stop != c.stop || (stop && e.Code != c.code) || (!stop && e != nil) {
			t.Errorf("%v: %+v %v", c.err, e, stop)
		}
	}
	// A rate limit keeps its retry time and HTTP status; its fix says when to retry and that
	// running the command again continues. The original error is not changed.
	orig := clierr.FromHTTP(429, "Rate Limit Exceeded", &wait)
	e, _ := Stop(orig)
	if e == orig || e.RetryAfter == nil || *e.RetryAfter != 30 || e.HTTPStatus != 429 || e.APIMessage != "Rate Limit Exceeded" ||
		e.Fix != "Wait 30 seconds, then run the same command. "+ContinueNote || orig.Fix == e.Fix {
		t.Errorf("rate limit stop %+v", e)
	}
	if e, _ := Stop(clierr.FromHTTP(429, "", nil)); !strings.HasSuffix(e.Fix, ContinueNote) || strings.HasPrefix(e.Fix, " ") {
		t.Errorf("rate limit without retry time: fix %q", e.Fix)
	}
	if e, _ := Stop(clierr.FromHTTP(401, "", nil)); strings.Contains(e.Fix, ContinueNote) || e.Fix != AuthInvalidFix {
		t.Errorf("401 fix %q", e.Fix)
	}
}

func TestInterrupted(t *testing.T) {
	bg := context.Background()
	done, cancel := context.WithCancel(bg)
	cancel()
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want bool
	}{
		{bg, nil, false},
		{nil, nil, false},
		{done, nil, true},
		{done, clierr.New(clierr.Network, ""), true},
		{bg, fmt.Errorf("x: %w", context.Canceled), true},
		{bg, clierr.New(clierr.Cancelled, ""), true},
		{bg, clierr.FromHTTP(429, "", nil), false},
		{bg, errors.New("plain"), false},
	} {
		if got := Interrupted(c.ctx, c.err); got != c.want {
			t.Errorf("Interrupted(%v, %v) = %v", c.ctx, c.err, got)
		}
	}
}

func TestCancelled(t *testing.T) {
	rc, _, stderr := runctx.NewTest("", nil)
	err := Cancelled(rc, "rm.cancelled", 100, 150)
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Cancelled || e.Message != "Interrupted after 100 of 150." || e.Fix != ContinueNote ||
		clierr.ExitCode(e.Code) != 130 {
		t.Errorf("err %+v", err)
	}
	if got := stderr.String(); got != "rm.cancelled: done=100 total=150\n" {
		t.Errorf("progress %q", got)
	}
}

func TestNotAttempted(t *testing.T) {
	got := NotAttempted([]string{"a", "b"}, clierr.RateLimited, func(id string) []output.Field {
		return []output.Field{{Name: "result", Value: nil}}
	})
	if len(got) != 2 || got[1].ID != "b" || got[1].OK || got[1].Error.Code != "RATE_LIMITED" ||
		got[1].Error.Message != "Not attempted." || !got[1].Error.NotAttempted || len(got[1].Fields) != 1 {
		t.Errorf("%+v", got)
	}
	if got := NotAttempted([]string{"a"}, clierr.Cancelled, nil); got[0].Fields != nil {
		t.Errorf("fields %+v", got[0].Fields)
	}
}

func TestPlural(t *testing.T) {
	if Plural(1, "asset", "assets") != "1 asset" || Plural(0, "asset", "assets") != "0 assets" || Plural(12, "a", "as") != "12 as" {
		t.Error("plural")
	}
}

func TestDeliveryConfig(t *testing.T) {
	creds := config.Credentials{CloudName: "demo", APISecret: "s",
		Options: map[string]string{"signature_algorithm": "sha256", "long_url_signature": "True", "secure_cdn_subdomain": "x"}}
	creds.Delivery.Secure = true
	creds.Delivery.CName = "img.example.com"
	creds.Delivery.SecureDistribution = "cdn.example.com"
	cfg := DeliveryConfig(creds)
	if cfg.CloudName != "demo" || !*cfg.Secure || *cfg.PrivateCDN || cfg.SignatureAlgorithm != "sha256" ||
		!*cfg.LongURLSignature || cfg.SecureCDNSubdomain == nil || *cfg.CName != "img.example.com" ||
		*cfg.SecureDistribution != "cdn.example.com" {
		t.Errorf("%+v", cfg)
	}
	cfg = DeliveryConfig(config.Credentials{CloudName: "demo"})
	if cfg.CName != nil || cfg.SecureDistribution != nil || cfg.SecureCDNSubdomain != nil || cfg.LongURLSignature != nil {
		t.Errorf("%+v", cfg)
	}
}
