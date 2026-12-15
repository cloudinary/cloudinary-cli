# Eager transformations

An eager transformation is a derived version of an asset that Cloudinary generates when the asset
is uploaded (or later, with `explicit`), instead of on the first request for it.

## The rule

A delivery URL uses an eager version only when the URL's transformation string is exactly the
eager one. Build the URL from the same string you passed as `eager`: a URL with any other
transformation, including one that adds or reorders components, gets nothing from it.

## Asking for eager versions with cld

`cld upload` has no `--eager` flag; pass it as an extra upload parameter when you upload a new
asset. Separate several transformations with `|`:

```bash
cld upload hero.jpg --param 'eager=c_fill,g_auto,h_400,w_400/f_webp/q_auto|c_scale,w_200/f_webp/q_auto'
```

The upload request then carries
`eager=c_fill,g_auto,h_400,w_400/f_webp/q_auto|c_scale,w_200/f_webp/q_auto`. Build the matching
URL with the same string:

```bash
cld url hero c_fill,g_auto,h_400,w_400/f_webp/q_auto
```

`cld upload` sends `overwrite=0`, so an asset that is already there is not replaced, and
`--param eager=...` is not the way to add eager versions to it: use `explicit-asset`, below.

Other routes that send the same parameter:

- `cld sync <local> <folder> --push -o eager '<transformation>'`, and `-o` on `cld upload_dir`
  and `cld uploader upload` (the old CLI's grammar).
- The raw Upload API operation:
  `cld api upload upload --resource-type image --file hero.jpg --eager '<transformation>'`.
- For an asset that is already uploaded:

  ```bash
  cld api assets explicit-asset --resource-type image --type upload --public-id hero --eager '<transformation>'
  ```

  Add `--dry-run` to see the request without sending it.

`--eager-async` on the `cld api` operations (or `--param eager_async=true`) asks for the versions
to be generated after the upload answers instead of before.
Add `--wait` to get the finished versions from the same command, with no webhook:
`cld upload hero.jpg --param 'eager=<tx>' --param eager_async=true --wait`. See
[polling-notifications.md](polling-notifications.md).

## f_auto

`cld learn` says to end delivery URLs with `/f_auto/q_auto`. This page makes no claim about
whether an eager transformation that contains `f_auto` gives a version those URLs use; see
Cloudinary's documentation on eager transformations before relying on it.
