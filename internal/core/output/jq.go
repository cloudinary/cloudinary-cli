package output

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"

	"github.com/itchyny/gojq"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Query is a compiled --jq expression.
//
// gojq is used as a library only: the query is compiled with no
// compiler options, so it has no environment loader (env and $ENV are empty
// objects), no input iterator (input and inputs fail to compile) and no
// module loader (import and include fail to compile). The expression can only
// see the JSON document it is run on.
type Query struct {
	code *gojq.Code
}

// CompileJQ parses and compiles expr. It is called before the command runs,
// so an invalid expression fails before any work. A parse or compile error
// is a USAGE error.
func CompileJQ(expr string) (*Query, error) {
	parsed, err := gojq.Parse(expr)
	if err != nil {
		return nil, jqInvalidError(err)
	}
	code, err := gojq.Compile(parsed)
	if err != nil {
		return nil, jqInvalidError(err)
	}
	return &Query{code: code}, nil
}

// jqMinOutputLimit is the smallest cap on the bytes Run buffers, and
// jqOutputFactor scales the cap with the size of the input document.
const (
	jqMinOutputLimit = 64 << 20
	jqOutputFactor   = 8
)

// jqOutputLimit is the cap on the bytes Run buffers for a document of
// docLen bytes: jqOutputFactor times docLen, but never less than minLimit.
func jqOutputLimit(docLen, minLimit int) int {
	return max(minLimit, jqOutputFactor*docLen)
}

// Run applies the query to doc, the JSON document the --json renderer
// produced, and returns one compact JSON value per result, each followed by
// "\n". A string result is printed as a quoted JSON string. Object keys in
// the results come out in gojq's sorted order, because gojq does not keep the
// key order of its input. No results returns zero bytes.
//
// A bare halt ends the output with success, as in jq: Run returns the
// results produced before it and a nil error. halt_error is a USAGE error.
//
// Run buffers every result, so that a failure leaves nothing partial. The
// buffer is capped at the larger of 64 MiB and eight times len(doc); a query
// whose output would pass the cap (repeat(.), for example) stops at once
// with a USAGE error.
//
// The query runs with ctx, so cancelling ctx stops a query that would
// otherwise never end; Run then returns ctx.Err() itself. A nil ctx is
// treated as context.Background(). halt_error and runtime errors are USAGE
// errors. A doc that is not valid JSON is a plain error (a bug in the
// caller). On any error Run returns nil data: nothing partial.
func (q *Query) Run(ctx context.Context, doc []byte) ([]byte, error) {
	return q.run(ctx, doc, jqOutputLimit(len(doc), jqMinOutputLimit))
}

// run is Run with the output cap given in bytes.
func (q *Query) run(ctx context.Context, doc []byte, limit int) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	input, err := jqDecode(doc)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	iter := q.code.RunWithContext(ctx, input)
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if err, isErr := v.(error); isErr {
			if jqBareHalt(err) {
				break
			}
			return nil, jqRunError(ctx, err)
		}
		b, err := gojq.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("output: encode --jq result: %w", err)
		}
		if len(b)+1 > limit-buf.Len() {
			return nil, jqTooMuchOutputError(limit)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// jqBareHalt reports whether err comes from a bare halt, which ends the
// output with success. gojq represents halt as a HaltError with a nil value
// and exit code 0, and halt_error as one with the input as its value and
// exit code 5 unless halt_error(n) gives another. So null | halt_error (nil
// value, code 5) stays an error; only null | halt_error(0) cannot be told
// apart from halt, and jq exits 0 for it too.
func jqBareHalt(err error) bool {
	var halt *gojq.HaltError
	return errors.As(err, &halt) && halt.Value() == nil && halt.ExitCode() == 0
}

// jqTooMuchOutputError is the USAGE error for output past the cap of limit
// bytes.
func jqTooMuchOutputError(limit int) *clierr.Error {
	size := strconv.Itoa(limit) + " bytes"
	if limit >= 1<<20 {
		size = strconv.Itoa(limit>>20) + " MiB"
	}
	e := clierr.New(clierr.Usage, "The --jq expression produced more than "+size+" of output.")
	e.Fix = "Limit the results, for example with `first(...)` or `limit(n; ...)`."
	return e
}

// jqInvalidError is the USAGE error for an expression that does not parse or
// compile.
func jqInvalidError(err error) *clierr.Error {
	e := clierr.New(clierr.Usage, "Invalid --jq expression: "+clierr.Sentence(err.Error()))
	e.Fix = "Check the jq syntax; the expression runs on the --json data."
	return e
}

// jqRunError maps an error value from the query's iterator to the error Run
// returns.
func jqRunError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var halt *gojq.HaltError
	if errors.As(err, &halt) {
		msg := "The --jq expression halted."
		if v := halt.Value(); v != nil {
			msg += " " + jqValueText(v)
		}
		e := clierr.New(clierr.Usage, msg)
		e.Fix = "Remove halt_error from the --jq expression."
		return e
	}
	e := clierr.New(clierr.Usage, "--jq failed: "+clierr.Sentence(err.Error()))
	e.Fix = "Check the expression against the --json data."
	return e
}

// jqValueText is the text of a halt value: a string as is, anything else as
// compact JSON.
func jqValueText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := gojq.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// jqDecode decodes doc into the values gojq accepts as input. It rejects
// trailing data after the first JSON value.
func jqDecode(doc []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("output: --jq input is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("output: --jq input has data after the JSON value")
	}
	return jqNormalize(v), nil
}

// jqNormalize replaces every json.Number in v, recursively, with an int when
// it is an integer that fits, a *big.Int when it is an integer that does not
// fit, and a float64 otherwise.
func jqNormalize(v any) any {
	switch v := v.(type) {
	case json.Number:
		return jqNumber(v)
	case []any:
		for i, e := range v {
			v[i] = jqNormalize(e)
		}
		return v
	case map[string]any:
		for k, e := range v {
			v[k] = jqNormalize(e)
		}
		return v
	default:
		return v
	}
}

// jqNumber converts one JSON number.
func jqNumber(n json.Number) any {
	s := n.String()
	if i, err := strconv.Atoi(s); err == nil {
		return i
	}
	if !strings.ContainsAny(s, ".eE") {
		if b, ok := new(big.Int).SetString(s, 10); ok {
			return b
		}
	}
	// Out of float64 range, Float64 returns ±Inf with a range error; gojq
	// encodes ±Inf as ±math.MaxFloat64, like jq, so the error is not needed.
	f, _ := n.Float64()
	return f
}
