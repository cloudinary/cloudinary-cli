# API recordings

Response bodies for the `cld api` tests (`internal/cli/api_test.go`). They are written by hand
in the shape the service returns, or recorded from it, and cleaned: the cloud name is `demo`, and there are no API keys, signatures, account IDs, e-mail
addresses or real asset URLs. The unusual spacing, key order, escapes and undeclared fields are
deliberate: the tests prove that stdout is these bytes, unchanged.

| File | Operation | Shows |
| --- | --- | --- |
| `list-images-1.json` | `assets list-images` | first page: `next_cursor`, undeclared fields, a non-ASCII ID |
| `list-images-2.json` | `assets list-images` | last page: no `next_cursor`, no trailing newline |
| `get-usage.json` | `usage get-usage` | an object with `\u` escapes and an undeclared field |
| `destroy-asset.json` | `upload destroy-asset` | the result of a signed call |
| `inspect-1.json`, `inspect-2.json` | `principals inspect` | a list under the dotted key `data.principals`, two pages |
| `get-users-1.json`, `get-users-2.json` | `users get-users` | numbered pages (`--page`) |
| `get-upload-preset.json` | `upload-presets get-upload-preset` | a preset's settings as the service returns them: lists and objects for tags, context, eager, transformation, headers and coordinates; JSON text for access control and breakpoints |
| `upload-preset-forms.json` | `upload-presets get-upload-preset` | read forms recorded from the service, each with the PUT body the service read back unchanged: eager with formats and a named transformation, conditions and variables with quoted words, fetch, text and underlay layers, JSON-text settings, escaped context, headers, metadata text, flags |
| `upload-preset-list.json` | `upload-presets get-upload-preset`, `list-upload-presets` | recorded on 22 presets: under `cases`, each preset's read (`get`), its listing entry (`list`) and the PUT that sent the listed text back (`put`; listed again afterwards, the text was byte-identical). The listing shows transformation and eager as the stored text, where the read does not include f_auto. Under `pages`, a listing of 10, 10 and 2 presets at the default page size. Names are `p_<case>` and the named transformation is `my_named`; external IDs and cursors are placeholders. The `eager_fauto*` and `tx_fauto_last_step` cases (`put` null) show that a chain of f_auto alone still reads as a non-empty `{}` step, so the read never looks empty when the listing has text |
| `upload-preset-forms.json`, `fauto_*` and `fwebp_*` entries | `upload-presets get-upload-preset` | what the read makes of f_auto (`sent` is the stored value): it is dropped without a trace (`f_auto,q_auto` reads as `q_auto`); f_webp reads as `format` in the step. No `put`: a merge never sends the read form back; it takes the stored text from list-upload-presets, which returned each of these as stored text (`"f_auto,q_auto"`) |
