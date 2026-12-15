package compat

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// This file is the old CLI's argument grammar (cloudinary-cli 1.18.0): how click split the
// command line into method, tokens and options (core/admin.py, core/uploader.py), how the
// tokens were typed (utils.py parse_option_value), grouped (group_params) and split into
// positional arguments and keyword options (parse_args_kwargs), and how Python then bound them
// to the SDK function's parameters.

// Family is the old command family: admin, uploader, collections, provisioning or utils.
type Family string

// The families.
const (
	Admin    Family = "admin"
	Uploader Family = "uploader"
	// Collections is core/collections.py: the Collections API (cloudinary.collections).
	Collections Family = "collections"
	// Provisioning is core/provisioning.py: the account-level Provisioning API
	// (cloudinary.provisioning), authenticated with CLOUDINARY_ACCOUNT_URL.
	Provisioning Family = "provisioning"
	// Utils is core/utils.py: the SDK utility methods, which build a URL or a signature
	// locally and send nothing.
	Utils Family = "utils"
)

// Families returns every family, in the order help lists them.
func Families() []Family {
	return []Family{Admin, Uploader, Utils, Provisioning, Collections}
}

// known reports whether f is a family.
func known(f Family) bool { return slices.Contains(Families(), f) }

// KV is one -o or -O option: a key and its value as given.
type KV struct {
	Key, Value string
}

// Invocation is an old-grammar command line, parsed.
type Invocation struct {
	Family Family
	Method string
	// Args are the tokens after the method, in order: positional values and key=value pairs.
	Args []string
	// Raw are the -o KEY VALUE options in order: values are kept as strings.
	Raw []KV
	// Parsed are the -O KEY VALUE options in order: values are typed.
	Parsed []KV
}

// Flags are the old command options that are not parameters of the call.
type Flags struct {
	// List is -ls, or a command line with no method: print the methods.
	List bool
	// Doc is -d: show the API reference address.
	Doc bool
	// AutoPaginate is -A (admin only): follow cursors.
	AutoPaginate bool
	// Force is -F: skip the confirmations. The old CLI had it on admin only; cld accepts it on
	// uploader, collections and provisioning too, where deletes now ask first.
	Force bool
	// FilterFields are the -ff values (admin only), in order.
	FilterFields []string
	// Save is the --save file, "" when not given.
	Save string
	// Help is --help.
	Help bool
}

// option is one click option of an old command. only, when set, lists the families that have
// it; an option with none is in every family.
type option struct {
	names []string
	nargs int // 0 for a flag
	only  []Family
}

// apiFamilies are the families that call an API: utils has neither -F, --save nor -d.
var apiFamilies = []Family{Admin, Uploader, Collections, Provisioning}

var oldOptions = []option{
	{names: []string{"-o", "--optional_parameter"}, nargs: 2},
	{names: []string{"-O", "--optional_parameter_parsed"}, nargs: 2},
	{names: []string{"-A", "--auto_paginate"}, only: []Family{Admin}},
	{names: []string{"-ff", "--filter_fields"}, nargs: 1, only: []Family{Admin}},
	{names: []string{"-F", "--force"}, only: apiFamilies},
	{names: []string{"-ls", "--ls"}},
	{names: []string{"--save"}, nargs: 1, only: apiFamilies},
	{names: []string{"-d", "--doc"}, only: apiFamilies},
	{names: []string{"--help"}},
}

// lookupOption returns the option called name in family f. Click files a name with a one-letter
// value after a one-character prefix as a short option, any other as a long one.
func lookupOption(f Family, name string, short bool) (*option, bool) {
	for i := range oldOptions {
		o := &oldOptions[i]
		if len(o.only) > 0 && !slices.Contains(o.only, f) {
			continue
		}
		for _, n := range o.names {
			isShort := len(n) == 2 && n[0] == '-' && n[1] != '-'
			if n == name && isShort == short {
				return o, true
			}
		}
	}
	return nil, false
}

// ParseArgv parses the words after `cld <family>` (or, for a root shortcut, the words starting
// with the method) as click parsed them for the old command: options may appear anywhere, short
// options may be clustered (-AF), a long option may carry =VALUE, and "--" ends the options. The
// commands in its errors are written for this machine's shells (ParseArgvFor).
func ParseArgv(f Family, argv []string) (Invocation, Flags, error) {
	return ParseArgvFor(runtime.GOOS, f, argv)
}

// ParseArgvFor is ParseArgv with the commands in its errors written for goos (shellword).
func ParseArgvFor(goos string, f Family, argv []string) (Invocation, Flags, error) {
	inv := Invocation{Family: f}
	var fl Flags
	if !known(f) {
		return inv, fl, usageErr(fmt.Sprintf("Unknown command family %q.", f), "Use cld admin, uploader, utils, provisioning or collections.")
	}
	rargs := slices.Clone(argv)
	var params []string
	take := func(name string, n int) ([]string, error) {
		if len(rargs) < n {
			word := "an argument"
			if n > 1 {
				word = fmt.Sprintf("%d arguments", n)
			}
			return nil, usageErr(fmt.Sprintf("Option '%s' requires %s.", name, word),
				fmt.Sprintf("Give %s after %s, for example: cld %s <method> -o KEY VALUE.", word, name, f))
		}
		v := rargs[:n:n]
		rargs = rargs[n:]
		return v, nil
	}
	apply := func(o *option, name string) error {
		var vals []string
		if o.nargs > 0 {
			var err error
			if vals, err = take(name, o.nargs); err != nil {
				return err
			}
		}
		switch o.names[0] {
		case "-o":
			inv.Raw = append(inv.Raw, KV{vals[0], vals[1]})
		case "-O":
			inv.Parsed = append(inv.Parsed, KV{vals[0], vals[1]})
		case "-A":
			fl.AutoPaginate = true
		case "-ff":
			fl.FilterFields = append(fl.FilterFields, vals[0])
		case "-F":
			fl.Force = true
		case "-ls":
			fl.List = true
		case "--save":
			fl.Save = vals[0]
		case "-d":
			fl.Doc = true
		case "--help":
			fl.Help = true
		}
		return nil
	}
	for len(rargs) > 0 {
		arg := rargs[0]
		rargs = rargs[1:]
		switch {
		case arg == "--":
			params = append(params, rargs...)
			rargs = nil
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			name, explicit, hasExplicit := strings.Cut(arg, "=")
			if o, ok := lookupOption(f, name, false); ok {
				if hasExplicit {
					if o.nargs == 0 {
						return inv, fl, usageErr(fmt.Sprintf("Option '%s' does not take a value.", name),
							fmt.Sprintf("Remove =%s after %s.", explicit, name))
					}
					rargs = append([]string{explicit}, rargs...)
				}
				if err := apply(o, name); err != nil {
					return inv, fl, err
				}
				continue
			}
			if e := globalAfterCommand(goos, f, argv, arg, rargs); e != nil {
				return inv, fl, e
			}
			if strings.HasPrefix(arg, "--") {
				return inv, fl, noSuchOption(f, name)
			}
			// Short options, possibly clustered: -AF, -otags VALUE.
			for i := 1; i < len(arg); i++ {
				name := "-" + arg[i:i+1]
				o, ok := lookupOption(f, name, true)
				if !ok {
					return inv, fl, noSuchOption(f, name)
				}
				if o.nargs > 0 {
					if i+1 < len(arg) {
						rargs = append([]string{arg[i+1:]}, rargs...)
					}
					if err := apply(o, name); err != nil {
						return inv, fl, err
					}
					break
				}
				if err := apply(o, name); err != nil {
					return inv, fl, err
				}
			}
		default:
			params = append(params, arg)
		}
	}
	if len(params) == 0 {
		fl.List = true
		return inv, fl, nil
	}
	inv.Method, inv.Args = params[0], params[1:]
	return inv, fl, nil
}

// OptionValues returns how many of the words after token the old grammar of family f takes as
// the values of the option(s) token names, as ParseArgv would: 2 after -o and -O, 1 after -ff
// and --save, one fewer when the first value is attached (-otags, --save=FILE), and 0 for a
// flag, an unknown option, a positional word or "--". The CLI's argument splitter uses it so an
// option's values reach ParseArgv untouched even when they look like flags.
func OptionValues(f Family, token string) int {
	if token == "--" || !strings.HasPrefix(token, "-") || len(token) < 2 {
		return 0
	}
	name, _, hasExplicit := strings.Cut(token, "=")
	if o, ok := lookupOption(f, name, false); ok {
		if hasExplicit {
			return max(o.nargs-1, 0)
		}
		return o.nargs
	}
	if strings.HasPrefix(token, "--") {
		return 0
	}
	for i := 1; i < len(token); i++ {
		o, ok := lookupOption(f, "-"+token[i:i+1], true)
		if !ok {
			return 0
		}
		if o.nargs > 0 {
			if i+1 < len(token) {
				return o.nargs - 1
			}
			return o.nargs
		}
	}
	return 0
}

// preCommandOptions are cld's global options of the old CLI that are read only before the
// command name, with whether the value
// is shown in a fix: a configuration name is, an address (it may hold a secret) never is.
var preCommandOptions = map[string]bool{"-C": true, "--config_saved": true, "-c": false, "--config": false}

// globalAfterCommand is the USAGE error for one of preCommandOptions given after the command
// (`cld admin ping -C prod`), which the old grammar does not read: the fix is the same line with
// the option and its value moved before the command (`cld -C prod admin ping`). token is the
// word being parsed, rest the words after it; nil when token is not such an option. Only an
// exact option triggers it: the option alone, with =VALUE for a long one, or -C with its value
// attached (-Cprod); -catalog is not -c atalog. In the suggested line an address and the value
// of a secret-named key=value word (or -o/-O KEY VALUE) are placeholders; the caller declares
// those values to the masker (DeclareRawSecrets).
//
// The line is written for goos (shellword); when a word of it cannot be written safely there,
// the fix says what to move in prose instead.
func globalAfterCommand(goos string, f Family, argv []string, token string, rest []string) error {
	name, value, hasValue := strings.Cut(token, "=")
	if strings.HasPrefix(token, "-") && !strings.HasPrefix(token, "--") {
		name, value, hasValue = token, "", false
		if len(token) > 2 && token[:2] == "-C" {
			name, value, hasValue = "-C", token[2:], true
		}
	}
	show, ok := preCommandOptions[name]
	if !ok {
		return nil
	}
	consumed := 1
	if !hasValue && len(rest) > 0 {
		value, hasValue, consumed = rest[0], true, 2
	}
	// The words before token, then those after its value, keep their order after the command.
	at := len(argv) - len(rest) - 1
	others := append(slices.Clone(argv[:at]), argv[min(at+consumed, len(argv)):]...)
	shown, ok := "<name>", true
	if !show {
		shown = "<url>"
	}
	if hasValue && show {
		shown, ok = shellword.Quote(goos, value)
	}
	words, wordsOK := shownWords(goos, others)
	e := clierr.New(clierr.Usage, fmt.Sprintf("No such option: %s. %s is a global option, read only before the command.", name, name))
	if !ok || !wordsOK {
		e.Fix = "Move it and its value before the command: cld " + name + " ... " + string(f) + " (" + shellword.NotShown + ")."
		return e
	}
	line := append([]string{"cld", name, shown, string(f)}, words...)
	e.Fix = "Move it before the command: " + strings.Join(line, " ")
	return e
}

// shownWords quotes each word for goos (shellword), with the value of a secret-named key=value
// word, or of -o/-O KEY VALUE with a secret-named KEY, as <key>; false when a word cannot be
// written safely there.
func shownWords(goos string, words []string) ([]string, bool) {
	out := make([]string, len(words))
	for i, w := range words {
		var ok bool
		switch k, _, isKV := strings.Cut(w, "="); {
		case isKV && !strings.HasPrefix(w, "-") && transport.SecretName(k):
			var q string
			q, ok = shellword.Quote(goos, k)
			out[i] = q + "=<" + k + ">"
		case i >= 2 && (words[i-2] == "-o" || words[i-2] == "-O") && transport.SecretName(words[i-1]):
			out[i], ok = "<"+words[i-1]+">", true
		default:
			out[i], ok = shellword.Quote(goos, w)
		}
		if !ok {
			return nil, false
		}
	}
	return out, true
}

// RawSecrets returns the values of the old-grammar words args that may be secrets, for the
// masker, before they are parsed (a parse error may echo them): a secret-named key=value
// word's value, the VALUE of -o/-O KEY VALUE with a secret-named KEY, and the value of -c or
// --config (an address with its secret).
func RawSecrets(args []string) []string {
	var out []string
	for i, a := range args {
		if k, v, ok := strings.Cut(a, "="); ok {
			if k == "--config" || (!strings.HasPrefix(a, "-") && transport.SecretName(k)) {
				out = append(out, v)
			}
		}
		if (a == "-o" || a == "-O") && i+2 < len(args) && transport.SecretName(args[i+1]) {
			out = append(out, args[i+2])
		}
		if (a == "-c" || a == "--config") && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

func noSuchOption(f Family, name string) error {
	return usageErr(fmt.Sprintf("No such option: %s", name),
		fmt.Sprintf("Run cld %s --help to see the options; a value that starts with - can follow --.", f))
}

// usageErr is a USAGE error with its own fix.
func usageErr(message, fix string) error {
	e := clierr.New(clierr.Usage, message)
	e.Fix = clierr.Sentence(fix)
	return e
}

// parseOptionValue is parse_option_value: true and false (or True and False) are booleans, then
// JSON, then the string itself; an integer 0 becomes the string "0" so that it is not dropped
// as falsy.
func parseOptionValue(s string) any {
	switch s {
	case "True", "true":
		return true
	case "False", "false":
		return false
	}
	v, ok := parseJSON(s)
	if !ok {
		return s
	}
	if i, isInt := v.(pyInt); isInt && i.zero() {
		return "0"
	}
	return v
}

// groupParams is group_params over the -o values (raw strings) then the -O values (typed): a
// key given more than once collects its values in a list, in order. A first value that is
// itself a list is extended rather than nested.
func groupParams(raw, parsed []KV) *Dict {
	d := newDict()
	add := func(k string, v any) {
		if old, ok := d.vals[k]; ok {
			list, isList := old.([]any)
			if !isList {
				list = []any{old}
			}
			d.Set(k, append(slices.Clone(list), v))
			return
		}
		d.Set(k, v)
	}
	for _, kv := range raw {
		add(kv.Key, kv.Value)
	}
	for _, kv := range parsed {
		add(kv.Key, parseOptionValue(kv.Value))
	}
	return d
}

// normalizeList is normalize_list_params: each string holding a comma is split on commas.
func normalizeList(v any) []any {
	out := []any{}
	for _, item := range buildArray(v) {
		if s, ok := item.(string); ok && strings.Contains(s, ",") {
			for _, part := range strings.Split(s, ",") {
				out = append(out, part)
			}
			continue
		}
		out = append(out, item)
	}
	return out
}

// signature returns the method's Python signature, as the old CLI printed it in errors.
func (m *Method) signature() string {
	parts := make([]string, 0, len(m.Args)+1)
	for i, a := range m.Args {
		if i < m.Required {
			parts = append(parts, a)
			continue
		}
		switch d := m.Defaults[i-m.Required].(type) {
		case string:
			parts = append(parts, fmt.Sprintf("%s='%s'", a, d))
		case pyInt:
			parts = append(parts, fmt.Sprintf("%s=%s", a, d))
		default:
			parts = append(parts, a+"=None")
		}
	}
	if !m.NoOptions {
		parts = append(parts, "**options")
	}
	return m.Name + "(" + strings.Join(parts, ", ") + ")"
}

// parseArgsKwargs is parse_args_kwargs: the first Required tokens are positional whatever they
// hold; after them a token with "=" is a keyword option (replacing an -o/-O value of that key)
// and any other token is positional. Extra positional tokens go to the last list-typed parameter
// not given as a keyword (dropped when that parameter is not positional). List-typed values are
// then split on commas.
func parseArgsKwargs(m *Method, tokens []string, kwargs *Dict) ([]any, error) {
	numArgs, numReq := len(m.Args), m.Required
	provided := len(tokens)
	overall := provided
	if provided < numArgs {
		for _, a := range m.Args[provided:] {
			if kwargs.Has(a) {
				overall++
			}
		}
	}
	if overall < numReq {
		return nil, usageErr(fmt.Sprintf("Function '%s' requires %d positional arguments.", m.signature(), numReq),
			fmt.Sprintf("Give %s, for example: cld %s %s %s.", strings.Join(m.Args[:numReq], " and "), m.Family, m.Name,
				strings.ToUpper(strings.Join(m.Args[:numReq], " "))))
	}
	args := make([]any, 0, len(tokens))
	cut := min(numReq, len(tokens))
	for _, t := range tokens[:cut] {
		args = append(args, parseOptionValue(t))
	}
	for _, t := range tokens[cut:] {
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			args = append(args, parseOptionValue(t))
			continue
		}
		kwargs.Set(k, parseOptionValue(v))
	}

	if len(args) > numReq {
		last := ""
		for i := len(m.ListParams) - 1; i >= 0; i-- {
			if !kwargs.Has(m.ListParams[i]) {
				last = m.ListParams[i]
				break
			}
		}
		if last != "" {
			pos := slices.Index(m.Args, last)
			idx := pos
			if idx < 0 {
				idx += len(args)
			}
			if idx < 0 || idx >= len(args) {
				return nil, usageErr(fmt.Sprintf("%s: list index out of range (the old CLI could not place the extra positional values).", m.Name),
					fmt.Sprintf("Give the optional values as key=value, for example: cld %s %s %s=VALUE.", m.Family, m.Name, m.Args[min(numReq, numArgs-1)]))
			}
			merged := []any{args[idx]}
			if numArgs < len(args) {
				merged = append(merged, args[numArgs:]...)
			}
			args[idx] = merged
			if numArgs < len(args) {
				args = args[:numArgs]
			}
		}
	}

	for _, lp := range m.ListParams {
		if pos := slices.Index(m.Args, lp); pos >= 0 && pos < len(args) {
			args[pos] = normalizeList(args[pos])
		}
		if kwargs.Has(lp) {
			kwargs.Set(lp, normalizeList(kwargs.Get(lp, nil)))
		}
	}
	return args, nil
}

// bind is Python's call func(*args, **kwargs): positional values fill the named parameters in
// order, keyword options fill the rest, defaults apply, and the remaining keywords are the
// function's **options, in order.
func bind(m *Method, args []any, kwargs *Dict) (map[string]any, *Dict, error) {
	if len(args) > len(m.Args) {
		return nil, nil, usageErr(
			fmt.Sprintf("%s() takes %d positional argument%s but %d were given", m.Name, len(m.Args), plural(len(m.Args)), len(args)),
			fmt.Sprintf("Give the other values as key=value; run cld %s -ls to see %s's parameters.", m.Family, m.Name))
	}
	named := map[string]any{}
	for i, v := range args {
		named[m.Args[i]] = v
	}
	opts := newDict()
	for _, k := range kwargs.keys {
		v := kwargs.vals[k]
		if slices.Contains(m.Args, k) {
			if _, dup := named[k]; dup {
				return nil, nil, usageErr(fmt.Sprintf("%s() got multiple values for argument '%s'", m.Name, k),
					fmt.Sprintf("Give %s once: either as a positional value or with -o/-O or %s=VALUE.", k, k))
			}
			named[k] = v
			continue
		}
		opts.Set(k, v)
	}
	for i, a := range m.Args {
		if _, ok := named[a]; ok {
			continue
		}
		if i < m.Required {
			return nil, nil, usageErr(fmt.Sprintf("%s() missing required argument: '%s'", m.Name, a),
				fmt.Sprintf("Give %s as a positional value: cld %s %s %s.", a, m.Family, m.Name, strings.ToUpper(a)))
		}
		named[a] = m.Defaults[i-m.Required]
	}
	if m.NoOptions && opts.Len() > 0 {
		k := opts.keys[0]
		return nil, nil, usageErr(fmt.Sprintf("%s() got an unexpected keyword argument '%s'", m.Name, k),
			fmt.Sprintf("Remove %s; %s takes only %s.", k, m.Name, strings.Join(m.Args, ", ")))
	}
	return named, opts, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
