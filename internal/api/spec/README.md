# Vendored API descriptions

`asset-management.json`, `environment-config.json`, `structured-metadata.json` and
`provisioning.json` are Cloudinary's API descriptions (OpenAPI), converted from YAML to JSON by a
maintainers' tool that is not in the public tree. `SOURCE.json` records each file's version,
operation count and SHA-256, and the first line of the generated table names the SHA-256 of the
four files together. They are never edited by hand: a test fails if a hash does not match.

`overlay.json` is hand-written: corrections the descriptions need (read or write, list keys,
parameter order, names). Every operation entry says why in its `why` field. Its `exclude` list
names operations and schema properties the descriptions mark as not public only in their text;
those, and every element marked `x-speakeasy-ignore`, get no command, parameter, help or
completion. A generator test fails if a description's text marks an element as internal and the
element is neither ignored nor on that list: add it there, with a `why`.
`internal/api/gen` reads both and writes `internal/api/ops/ops_gen.go`.

To update to newer descriptions:

1. Vendor them with the maintainers' tool, which rewrites the JSON files and `SOURCE.json`.
2. Run `go generate ./internal/api/...`. If it fails, a new operation needs an overlay entry; the
   error names it.
3. Read the diff of `internal/api/ops/ops_gen.go`, then commit the JSON files, `SOURCE.json`,
   `overlay.json` and `ops_gen.go` together.
