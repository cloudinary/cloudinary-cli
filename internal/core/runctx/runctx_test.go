package runctx

import (
	"context"
	"errors"
	"io"
	"testing"
)

func TestZeroValueIsSafe(t *testing.T) {
	var c Context
	if got := c.Getenv("HOME"); got != "" {
		t.Errorf("Getenv on zero value = %q, want empty", got)
	}
	if c.NoColor() {
		t.Error("NoColor on zero value = true, want false")
	}
	if c.Context() == nil {
		t.Fatal("Context on zero value = nil, want context.Background()")
	}
	if err := c.Context().Err(); err != nil {
		t.Errorf("Context on zero value has error %v, want nil", err)
	}
}

func TestNilReceiverIsSafe(t *testing.T) {
	var c *Context
	if got := c.Getenv("HOME"); got != "" {
		t.Errorf("Getenv on nil = %q, want empty", got)
	}
	if c.NoColor() {
		t.Error("NoColor on nil = true, want false")
	}
	if c.Context() == nil {
		t.Error("Context on nil = nil, want context.Background()")
	}
}

func TestGetenv(t *testing.T) {
	tests := []struct {
		name   string
		lookup func(string) (string, bool)
		key    string
		want   string
	}{
		{"nil lookup", nil, "A", ""},
		{"unset", mapLookup(map[string]string{"B": "x"}), "A", ""},
		{"set", mapLookup(map[string]string{"A": "value"}), "A", "value"},
		{"set empty", mapLookup(map[string]string{"A": ""}), "A", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Context{LookupEnv: tt.lookup}
			if got := c.Getenv(tt.key); got != tt.want {
				t.Errorf("Getenv(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestNoColor(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"unset", nil, false},
		{"empty", map[string]string{"NO_COLOR": ""}, false},
		{"non-empty", map[string]string{"NO_COLOR": "1"}, true},
		{"any value", map[string]string{"NO_COLOR": "false"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, _ := NewTest("", tt.env)
			if got := c.NoColor(); got != tt.want {
				t.Errorf("NoColor() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContext(t *testing.T) {
	type ctxKey struct{}
	parent := context.WithValue(context.Background(), ctxKey{}, "v")

	tests := []struct {
		name    string
		ctx     context.Context
		wantVal any
	}{
		{"nil", nil, nil},
		{"set", parent, "v"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Context{Ctx: tt.ctx}
			got := c.Context()
			if got == nil {
				t.Fatal("Context() = nil")
			}
			if v := got.Value(ctxKey{}); v != tt.wantVal {
				t.Errorf("Context().Value = %v, want %v", v, tt.wantVal)
			}
		})
	}
}

func TestContextCancellationPropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Context{Ctx: ctx}
	if err := c.Context().Err(); err != nil {
		t.Fatalf("before cancel: Err = %v, want nil", err)
	}
	cancel()
	<-c.Context().Done()
	if err := c.Context().Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("after cancel: Err = %v, want context.Canceled", err)
	}
}

func TestNewTestWiring(t *testing.T) {
	env := map[string]string{"CI": "true"}
	c, stdout, stderr := NewTest("hello\n", env)

	in, err := io.ReadAll(c.Stdin)
	if err != nil {
		t.Fatalf("reading stdin: %v", err)
	}
	if string(in) != "hello\n" {
		t.Errorf("stdin = %q, want %q", in, "hello\n")
	}

	if _, err := io.WriteString(c.Stdout, "data"); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}
	if _, err := io.WriteString(c.Stderr, "summary"); err != nil {
		t.Fatalf("writing stderr: %v", err)
	}
	if stdout.String() != "data" {
		t.Errorf("stdout buffer = %q, want %q", stdout.String(), "data")
	}
	if stderr.String() != "summary" {
		t.Errorf("stderr buffer = %q, want %q", stderr.String(), "summary")
	}

	if c.StdinIsTerminal || c.StdoutIsTerminal || c.StderrIsTerminal {
		t.Errorf("terminal flags = %v %v %v, want all false",
			c.StdinIsTerminal, c.StdoutIsTerminal, c.StderrIsTerminal)
	}
	if c.Ctx == nil || c.Ctx.Err() != nil {
		t.Errorf("Ctx = %v, want a live background context", c.Ctx)
	}
	if c.Options.JSON || c.Options.NDJSON || c.Options.IDs || c.Options.Null ||
		c.Options.Fields != nil || c.Options.JQ != "" || c.Options.Quiet ||
		c.Options.NoInput || c.Options.Yes || c.Options.DryRun ||
		c.Options.Help || c.Options.Version {
		t.Errorf("Options = %+v, want zero", c.Options)
	}

	if got := c.Getenv("CI"); got != "true" {
		t.Errorf("Getenv(CI) = %q, want %q", got, "true")
	}

	// Mutating the caller's map after NewTest must not change the context.
	env["CI"] = "false"
	env["NEW"] = "x"
	delete(env, "CI")
	if got := c.Getenv("CI"); got != "true" {
		t.Errorf("after mutation Getenv(CI) = %q, want %q", got, "true")
	}
	if _, ok := c.LookupEnv("NEW"); ok {
		t.Error("after mutation NEW is visible, want env copied")
	}
}

func TestNewTestNilEnv(t *testing.T) {
	c, _, _ := NewTest("", nil)
	if c.LookupEnv == nil {
		t.Fatal("LookupEnv = nil, want a lookup over an empty environment")
	}
	if _, ok := c.LookupEnv("PATH"); ok {
		t.Error("LookupEnv(PATH) found a value, want empty environment")
	}
	in, err := io.ReadAll(c.Stdin)
	if err != nil || len(in) != 0 {
		t.Errorf("stdin = %q, %v; want empty", in, err)
	}
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestDeclareSecret(t *testing.T) {
	var nilCtx *Context
	nilCtx.DeclareSecret("x") // must not panic
	(&Context{}).DeclareSecret("x")

	var got []string
	rc := &Context{SecretSink: func(s string) { got = append(got, s) }}
	rc.DeclareSecret("a")
	rc.DeclareSecret("b")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("sink received %q, want [a b]", got)
	}
	if rc, _, _ := NewTest("", nil); rc.SecretSink != nil {
		t.Error("NewTest set a SecretSink")
	}
}
