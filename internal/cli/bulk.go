package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/clone"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/migrate"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/regen"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/search"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/searchfolders"
	synccmd "github.com/cloudinary/cloudinary-cli/v2/internal/commands/sync"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/uploaddir"
)

// The bulk commands: each
// is built like a task command (newTask), from its package's Use, Short, Long, Examples, Fields,
// BindFlags and argument bounds, with a fresh set of options for this root. Root help lists
// them after the task commands, in the order of bulkCommands.
//
// Adding one is the same few steps each time: a newTask line in bulkCommands at its place; a
// line in bulkOldFlags naming its old multi-letter short flags and two-value flags (the maps
// its package exports), so the pre-pass rewrites them under that command only.

// bulkCommands builds the bulk commands, in the order root help lists them.
func bulkCommands() []*cobra.Command {
	syncer, dir, copier, regenerate := &synccmd.Options{}, &uploaddir.Options{}, &clone.Options{}, &regen.Options{}
	mig, folders := &migrate.Options{}, &searchfolders.Options{}
	// A dry run's default table adds asset_folder (where each file lands); a run that uploads
	// keeps its columns, and every row carries the field for --fields and --json.
	dirCmd := newTask(taskSpec{uploaddir.Use, uploaddir.Short, uploaddir.Long, uploaddir.Examples(),
		append(uploaddir.Fields(), uploaddir.FieldURL), uploaddir.MinArgs, uploaddir.MaxArgs, dir.Run,
		func(fs *pflag.FlagSet) { uploaddir.BindFlags(fs, dir) }})
	return []*cobra.Command{
		newTask(taskSpec{synccmd.Use, synccmd.Short, synccmd.Long, synccmd.Examples(), synccmd.Fields(), synccmd.MinArgs,
			synccmd.MaxArgs, syncer.Run, func(fs *pflag.FlagSet) { synccmd.BindFlags(fs, syncer) }}),
		// -d returns an object with url only: --fields is checked against that, not the batch's
		// fields, so --fields url is not rejected with -d and not accepted without it.
		withDryRunDefaultFields(withRunFields(dirCmd,
			dir.Run, func() []string {
				if dir.Doc {
					return []string{uploaddir.FieldURL}
				}
				return uploaddir.Fields()
			}), uploaddir.DefaultFields(), uploaddir.DryRunDefaultFields()),
		newTask(taskSpec{clone.Use, clone.Short, clone.Long, clone.Examples(), clone.Fields(), clone.MinArgs, clone.MaxArgs,
			copier.Run, func(fs *pflag.FlagSet) { clone.BindFlags(fs, copier) }}),
		newTask(taskSpec{regen.Use, regen.Short, regen.Long, regen.Examples(), regen.Fields(), regen.MinArgs, regen.MaxArgs,
			regenerate.Run, func(fs *pflag.FlagSet) { regen.BindFlags(fs, regenerate) }}),
		newTask(taskSpec{migrate.Use, migrate.Short, migrate.Long, migrate.Examples(), migrate.Fields(), migrate.MinArgs,
			migrate.MaxArgs, mig.Run, func(fs *pflag.FlagSet) { migrate.BindFlags(fs, mig) }}),
		// Like upload_dir, -d returns an object with url only.
		withSearchFields(withDefaultFields(withRunFields(newTask(taskSpec{searchfolders.Use, searchfolders.Short, "", searchfolders.Examples(),
			append(searchfolders.Fields(), search.FieldURL), searchfolders.MinArgs, noMax, folders.Run,
			func(fs *pflag.FlagSet) { searchfolders.BindFlags(fs, folders) }}),
			folders.Run, func() []string {
				if folders.Doc {
					return []string{search.FieldURL}
				}
				return searchfolders.Fields()
			}), searchfolders.DefaultFields()...), &folders.Options, folders.Run, func() []string {
			if folders.Doc {
				return []string{search.FieldURL}
			}
			return searchfolders.Fields()
		}),
	}
}

// withRunFields makes cmd check --fields, before run, against the names fieldsFor returns once
// the flags are parsed, instead of every name it declares (which help lists): for a command
// whose records depend on a flag, such as -d returning only a url. The names fieldsFor returns
// before any flag is parsed are the records' fields: help lists those of them that are not
// default columns (recordFields). It returns cmd.
func withRunFields(cmd *cobra.Command, run RunFunc, fieldsFor func() []string) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		st := stateOf(cmd)
		st.idDefault = idDefault(cmd)
		st.defaults = defaultFields(cmd)
		return st.call(run, args, fieldsFor(), false)
	}
	cmd.Annotations[recordFieldsAnnotation] = strings.Join(fieldsFor(), ",")
	return cmd
}

// withDryRunDefaultFields sets cmd's default columns for each run: dry for a --dry-run, else
// real. It wraps cmd.RunE, so it goes on after withRunFields.
func withDryRunDefaultFields(cmd *cobra.Command, real, dry []string) *cobra.Command {
	inner := cmd.RunE
	withDefaultFields(cmd, real...)
	cmd.RunE = func(c *cobra.Command, args []string) error {
		names := real
		if f := c.Flag("dry-run"); f != nil && f.Value.String() == "true" {
			names = dry
		}
		withDefaultFields(c, names...)
		return inner(c, args)
	}
	return cmd
}

// recordFieldsAnnotation holds the fields of a withRunFields command's records, comma-separated.
const recordFieldsAnnotation = "cld:record-fields"

// recordFields returns the fields of cmd's records: those withRunFields recorded, or else its
// declared fields.
func recordFields(cmd *cobra.Command) []string {
	if v := cmd.Annotations[recordFieldsAnnotation]; v != "" {
		return strings.Split(v, ",")
	}
	return declaredFields(cmd)
}

// oldFlagSet is one command's old flags that pflag cannot declare, for the pre-pass.
type oldFlagSet struct {
	command string
	// short maps the old multi-letter short flags to long ones (oldShortFlags).
	short map[string]string
	// sort maps the old two-value sort flag, FIELD DIR, to its long one (oldSortFlag).
	sort map[string]string
	// pairs maps the old two-value -o KEY VALUE and -O KEY VALUE to their long ones (oldPairFlag).
	pairs map[string]string
	// address marks a command whose positional argument may be a cloudinary:// address, which
	// the pre-pass declares secret (targetAddress).
	address bool
}

// bulkOldFlags are the old flags of the bulk commands, from the maps each package exports.
var bulkOldFlags = []oldFlagSet{
	{command: useName(synccmd.Use), short: synccmd.OldShortFlags(), pairs: synccmd.OldTwoValueFlags()},
	{command: uploaddir.Name, short: uploaddir.OldShortFlags(), pairs: uploaddir.OldTwoValueFlags()},
	{command: useName(clone.Use), short: clone.OldShortFlags(), address: true},
	{command: useName(regen.Use), short: regen.OldShortFlags()},
	{command: useName(migrate.Use), short: migrate.OldShortFlags()},
	{command: useName(searchfolders.Use), short: searchfolders.OldShortFlags(), sort: searchfolders.OldTwoValueFlags()},
}

// useName is the command name of a usage line: its first word.
func useName(use string) string {
	name, _, _ := strings.Cut(use, " ")
	return name
}

// oldFlagRules returns the pre-pass rules for sets, each scoped to its command: the address
// rule first, then the multi-letter short flags, the sort flag and the -o/-O pairs.
func oldFlagRules(sets []oldFlagSet) []rewriteRule {
	var out []rewriteRule
	for _, s := range sets {
		if s.address {
			out = append(out, rewriteRule{name: "old " + s.command + " target address", command: s.command, apply: targetAddress})
		}
		if len(s.short) > 0 {
			out = append(out, rewriteRule{name: "old " + s.command + " short flags", command: s.command, apply: oldShortFlags(s.short)})
		}
		if len(s.sort) > 0 {
			out = append(out, rewriteRule{name: "old " + s.command + " two-value sort", command: s.command, apply: oldSortFlag(s.sort)})
		}
		if len(s.pairs) > 0 {
			out = append(out, rewriteRule{name: "old " + s.command + " KEY VALUE options", command: s.command, apply: oldPairFlag(s.pairs)})
		}
	}
	return out
}
