package assets

import (
	"context"
	"net/http"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// FolderMode is a product environment's folder mode: how asset folders relate to public IDs.
type FolderMode string

// The two folder modes.
const (
	// FolderFixed: the folder is part of the public ID.
	FolderFixed FolderMode = "fixed"
	// FolderDynamic: the asset folder is separate from the public ID.
	FolderDynamic FolderMode = "dynamic"
)

// FolderModes returns the folder modes a flag may name, as a new slice.
func FolderModes() []string { return []string{string(FolderFixed), string(FolderDynamic)} }

// FolderModeFlag is the old flag that sets the folder mode instead of asking the service.
const FolderModeFlag = "-fm"

// ResolveFolderMode returns the folder mode named by flag when it is set ("fixed" or
// "dynamic", any letter case, as the old CLI's choice was; anything else is USAGE). Otherwise
// it asks the service, GET /v1_1/<cloud>/config?settings=true, and reads settings.folder_mode;
// an answer without a known one is API with a fix naming -fm. Errors of the request (a 401,
// a rate limit) are returned as the client gives them.
func ResolveFolderMode(ctx context.Context, c *transport.Client, cloud, flag string) (FolderMode, error) {
	if flag != "" {
		switch m := FolderMode(strings.ToLower(flag)); m {
		case FolderFixed, FolderDynamic:
			return m, nil
		}
		return "", UsageError(FolderModeFlag+" \""+flag+"\" is not a folder mode.",
			"Pass "+FolderModeFlag+" fixed or "+FolderModeFlag+" dynamic, or leave it out to use the product environment's mode.")
	}
	path, err := Path(cloud, "config")
	if err != nil {
		return "", err
	}
	resp, err := c.Do(ctx, transport.Request{
		Method:     http.MethodGet,
		Path:       path,
		Query:      []transport.Pair{{Key: "settings", Value: "true"}},
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	if err != nil {
		return "", err
	}
	m, err := Decode(resp.Body)
	if err != nil {
		return "", err
	}
	settings, _ := m["settings"].(map[string]any)
	mode, _ := settings["folder_mode"].(string)
	switch fm := FolderMode(strings.ToLower(mode)); fm {
	case FolderFixed, FolderDynamic:
		return fm, nil
	}
	e := clierr.New(clierr.API, "The service did not say which folder mode this product environment uses.")
	e.Fix = "Pass " + FolderModeFlag + " fixed or " + FolderModeFlag + " dynamic to set it."
	return "", e
}
