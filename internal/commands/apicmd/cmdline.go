package apicmd

import (
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// hiddenValue replaces the value of a secret parameter in a command line.
const hiddenValue = "****"

// commandLine rebuilds the run's command line for a next action: the command's path, every
// flag given (its own and the global ones, except --help and --all) with shell-safe quoting for
// goos (shellword; false when a value cannot be written safely there),
// the unknown parameters sent (not one fixed on a terminal: its flag is among the flags), and --flag value last in place of any earlier value of flag.
// The value of a secret parameter is ****; the runner masks any other secret.
func (o *opCmd) commandLine(goos, flag, value string) (string, bool) {
	parts := []string{o.path()}
	ok := true
	shellQuote := func(s string) string {
		q, qok := shellword.Quote(goos, s)
		ok = ok && qok
		return q
	}
	secret := map[string]bool{}
	for _, p := range o.params {
		if p.Secret || transport.SecretName(p.Name) {
			secret[p.flag] = true
		}
	}
	o.cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Changed || f.Name == flag || f.Name == "help" || f.Name == flagAll {
			return
		}
		name := "--" + f.Name
		if pv, ok := f.Value.(*paramValue); ok {
			for _, raw := range pv.raw {
				switch {
				case secret[f.Name]:
					parts = append(parts, name, hiddenValue)
				case pv.typ == ops.TypeBoolean && raw == "true":
					parts = append(parts, name)
				case pv.typ == ops.TypeBoolean:
					parts = append(parts, name+"="+shellQuote(raw))
				default:
					parts = append(parts, name, shellQuote(raw))
				}
			}
			return
		}
		switch f.Value.Type() {
		case "bool":
			if f.Value.String() == "true" {
				parts = append(parts, name)
			} else {
				parts = append(parts, name+"="+f.Value.String())
			}
		case "stringSlice":
			parts = append(parts, name, shellQuote(strings.TrimSuffix(strings.TrimPrefix(f.Value.String(), "["), "]")))
		default:
			parts = append(parts, name, shellQuote(f.Value.String()))
		}
	})
	for _, u := range o.sent {
		if u.secret() {
			parts = append(parts, "--"+u.Name+"="+hiddenValue)
			continue
		}
		parts = append(parts, "--"+u.Name+"="+shellQuote(u.Value))
	}
	parts = append(parts, "--"+flag, shellQuote(value))
	if !ok {
		return "", false
	}
	return strings.Join(parts, " "), true
}
