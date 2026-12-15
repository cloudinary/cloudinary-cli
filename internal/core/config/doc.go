package config

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// Edits of a Doc. They are pure: Store.Update runs them under the lock and writes the result.

// Get returns the member named name.
func (d *Doc) Get(name string) (Member, bool) {
	i, ok := d.index[canonKey(name)]
	if !ok {
		return Member{}, false
	}
	return d.members[i].public(), true
}

// Names returns the configuration names: every key except the reserved __x__ ones, in file
// order. A name whose value is not a string is included; Get tells it apart.
func (d *Doc) Names() []string {
	var out []string
	for _, m := range d.members {
		if k := string(m.key.str); !Reserved(k) {
			out = append(out, k)
		}
	}
	return out
}

// Default returns the __default__ value when it is a string naming one of Names, else "".
func (d *Doc) Default() string {
	i, ok := d.index[canonKey(defaultKey)]
	if !ok || d.members[i].val.kind != kindString {
		return ""
	}
	def := d.members[i].val.str
	j, ok := d.index[string(appendPyString(nil, def))]
	if !ok || Reserved(string(d.members[j].key.str)) {
		return ""
	}
	return string(def)
}

// Set sets name to the string address. An existing key keeps its place; a new one is appended,
// as a Python dict does. It reports whether name was already there.
func (d *Doc) Set(name, address string) (replaced bool) {
	_, replaced = d.index[canonKey(name)]
	raw, val := stringValue(address)
	d.put(pyValue{kind: kindString, str: []rune(name)}, raw, val)
	return replaced
}

// Remove deletes the member named name and reports whether it was there.
func (d *Doc) Remove(name string) bool {
	return d.removeCanon(canonKey(name))
}

func (d *Doc) removeCanon(canon string) bool {
	i, ok := d.index[canon]
	if !ok {
		return false
	}
	d.members = append(d.members[:i], d.members[i+1:]...)
	delete(d.index, canon)
	for j := i; j < len(d.members); j++ {
		d.index[d.members[j].canon] = j
	}
	return true
}

// SetDefault stores name as __default__. A valid stored default keeps its place; a missing one
// is appended. A stored default the old CLI would discard on reading (one naming no entry, or
// not a string) is removed first and the new one appended, which is where the old CLI puts it.
func (d *Doc) SetDefault(name string) {
	if d.pyDangling() {
		d.removeCanon(canonKey(defaultKey))
	}
	d.Set(defaultKey, name)
}

// StoredDefault returns what __default__ holds, as -ud clears it: its text when it is a string
// (whether or not it names a configuration, a reserved-looking key included, as the old CLI's
// clear_default_config removes it whatever it names), or its JSON text for any other value but
// null. ok is false when there is no __default__ or it is null, which means no default.
func (d *Doc) StoredDefault() (value string, ok bool) {
	i, ok := d.index[canonKey(defaultKey)]
	if !ok {
		return "", false
	}
	m := d.members[i]
	switch m.val.kind {
	case kindNull:
		return "", false
	case kindString:
		return m.public().Str, true
	}
	return string(m.public().Raw), true
}

// ClearDefault deletes __default__ (it is never set to null) and reports whether it was there.
func (d *Doc) ClearDefault() bool {
	return d.Remove(defaultKey)
}

// The old CLI's default rules (cloudinary_cli/utils/config_utils.py) see every key except
// __default__ as a configuration, reserved-looking ones included. They are ported with that view.

// pyNames returns the keys the old CLI's user_config_names returns: every key but __default__.
func (d *Doc) pyNames() []string {
	dk := canonKey(defaultKey)
	var out []string
	for _, m := range d.members {
		if m.canon != dk {
			out = append(out, m.canon)
		}
	}
	return out
}

// pyDefault returns the canonical form of the default the old CLI's load_config keeps: the
// __default__ value when it names another key, else "".
func (d *Doc) pyDefault() string {
	dk := canonKey(defaultKey)
	i, ok := d.index[dk]
	if !ok || d.members[i].val.kind != kindString {
		return ""
	}
	c := string(appendPyString(nil, d.members[i].val.str))
	if c == dk {
		return ""
	}
	if _, ok := d.index[c]; !ok {
		return ""
	}
	return c
}

// pyDangling reports whether __default__ is present but would be dropped by the old CLI's
// load_config. A null __default__ is kept there (its rectify step skips None), so it is not
// dangling: a later write sets it in place.
func (d *Doc) pyDangling() bool {
	i, ok := d.index[canonKey(defaultKey)]
	return ok && d.members[i].val.kind != kindNull && d.pyDefault() == ""
}

// DefaultResult says what a save did to the default, as the old CLI's save_named_config does.
type DefaultResult int

const (
	// DefaultNo: the saved configuration is not the default.
	DefaultNo DefaultResult = iota
	// DefaultMade: the save made it the default (asked for, or the automatic rule).
	DefaultMade
	// DefaultAlready: it was already the default, which was left as it was.
	DefaultAlready
)

// SaveConfig saves name with address and applies the old CLI's default rule: it becomes the
// default when setDefault is true, or when after the save it is the only configuration, no
// default is stored and the environment configures nothing (envConfigured false).
//
// A stored default naming no entry is kept, unlike the old CLI, which drops it on any write,
// except when it names the configuration being saved: then it is removed,
// as the old CLI would, rather than silently becoming valid.
func (d *Doc) SaveConfig(name, address string, setDefault, envConfigured bool) DefaultResult {
	canon := canonKey(name)
	wasDefault := d.pyDefault() == canon
	if !wasDefault && d.pyDangling() {
		if i := d.index[canonKey(defaultKey)]; d.members[i].val.kind == kindString &&
			string(appendPyString(nil, d.members[i].val.str)) == canon {
			d.ClearDefault()
		}
	}
	d.Set(name, address)
	if wasDefault {
		return DefaultAlready
	}
	names := d.pyNames()
	sole := len(names) == 1 && names[0] == canon && !envConfigured
	if setDefault || (sole && d.pyDefault() == "") {
		d.SetDefault(name)
		return DefaultMade
	}
	return DefaultNo
}

// RemoveConfig removes the configuration name as the old CLI's remove_named_config does. When it
// was the default, the default is deleted, and a lone surviving configuration is made the
// default (appended at the end) unless the environment configures something. It reports whether
// name was there; when it was not, the Doc is unchanged.
func (d *Doc) RemoveConfig(name string, envConfigured bool) (removed bool) {
	canon := canonKey(name)
	if canon == canonKey(defaultKey) {
		return false
	}
	wasDefault := d.pyDefault() == canon
	if !d.removeCanon(canon) {
		return false
	}
	if wasDefault {
		d.ClearDefault()
		if names := d.pyNames(); len(names) == 1 && !envConfigured {
			m := d.members[d.index[names[0]]]
			d.SetDefault(string(m.key.str))
		}
	}
	return true
}

// Row names the command shows for configurations that are not saved; a saved name may not
// take them.
var syntheticNames = []string{"(environment)", "(command-line)"}

// ValidName checks name can be saved as a configuration name: not empty, not reserved (the old
// CLI reserves any name that starts and ends with "__"), no control characters, not starting
// with "-", and not one of the rows the command shows for the environment and command line.
func ValidName(name string) error {
	usage := func(msg, fix string) error {
		e := clierr.New(clierr.Usage, msg)
		e.Fix = fix
		return e
	}
	switch {
	case name == "":
		return usage("The configuration name is empty.", "Give a name, such as production.")
	case strings.TrimSpace(name) == "":
		return usage("The configuration name is blank.", "Give a name made of letters or digits, such as production.")
	case strings.TrimSpace(name) != name:
		return usage("The configuration name starts or ends with a space.", "Give the name without spaces around it, such as production.")
	case !utf8.ValidString(name):
		return usage("The configuration name is not valid UTF-8.", "Use a name made of printable characters.")
	case strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"):
		return usage("Names that start and end with \"__\" are reserved by the configuration file.", "Choose a name that does not start and end with two underscores.")
	case strings.HasPrefix(name, "-"):
		return usage("A configuration name may not start with \"-\".", "Choose a name that starts with a letter or digit.")
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return usage("The configuration name contains a control character.", "Use a name made of printable characters.")
	}
	for _, s := range syntheticNames {
		if name == s {
			return usage("\""+s+"\" is reserved for a configuration that is not saved.", "Choose another name.")
		}
	}
	return nil
}
