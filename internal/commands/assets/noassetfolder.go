package assets

import (
	"fmt"
	"path"
	"strings"
)

// NoAssetFolder reports whether the answer m to an upload that did not send asset_folder shows
// an asset that is in no asset folder although its public ID has a slash in it: the public ID's
// path is not a folder in dynamic folder mode, so listing or searching that folder does not find
// the asset. Only an answer that says so counts: asset_folder present and "" and a display_name
// (both exist only in dynamic folder mode; a fixed-folder-mode answer has neither). It returns
// the public ID.
func NoAssetFolder(m map[string]any, sentAssetFolder bool) (string, bool) {
	if sentAssetFolder || m == nil {
		return "", false
	}
	af, ok := m[FieldAssetFolder].(string)
	if !ok || af != "" {
		return "", false
	}
	if _, ok := m[FieldDisplayName].(string); !ok {
		return "", false
	}
	id, _ := m[FieldPublicID].(string)
	if !strings.Contains(strings.Trim(id, "/"), "/") {
		return "", false
	}
	return id, true
}

// NoAssetFolderTip is the tip for the public IDs NoAssetFolder found (at least one): it says
// they are in no asset folder and why, and ends with how, which says how to set one.
func NoAssetFolderTip(ids []string, how string) string {
	if len(ids) == 1 {
		dir := path.Dir(strings.Trim(ids[0], "/"))
		return fmt.Sprintf("The asset %s is in no asset folder: in dynamic folder mode the path in a public ID is not a "+
			"folder, so the folder %s does not list it. %s", ids[0], dir, how)
	}
	return fmt.Sprintf("%d assets, such as %s, are in no asset folder: in dynamic folder mode the path in a public ID "+
		"is not a folder, so listing that folder does not find them. %s", len(ids), ids[0], how)
}
