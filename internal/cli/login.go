package cli

import (
	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/login"
)

// newLogin builds `cld login` with a fresh set of options for this root.
func newLogin() *cobra.Command {
	opts := &login.Options{}
	cmd := withFields(command(login.Use, login.Short, opts.Run), login.Fields()...)
	cmd.Long = login.Long
	cmd.Args = noArgs
	setExamples(cmd, login.Examples()...)
	login.BindFlags(cmd.Flags(), opts)
	return cmd
}

// newLogout builds `cld logout` with a fresh set of options for this root.
func newLogout() *cobra.Command {
	opts := &login.LogoutOptions{}
	cmd := withFields(command(login.LogoutUse+" [account | name]", login.LogoutShort, opts.Run), login.LogoutFields()...)
	cmd.Long = login.LogoutLong
	cmd.Args = argsBetween(0, login.LogoutMaxArgs)
	setExamples(cmd, login.LogoutExamples()...)
	login.BindLogoutFlags(cmd.Flags(), opts)
	return cmd
}
