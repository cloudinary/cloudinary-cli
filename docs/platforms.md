# Platform behaviour

`cld` is one binary for Linux, macOS and Windows. Almost everything behaves the same on all
three; this page lists what does not, and what `cld` does about it.

## Where the cache lives

`cld` keeps three small caches, all under one user cache directory:

| Cache | Path under the cache directory |
| --- | --- |
| Interrupted uploads, for resuming (`cld upload`, `cld upload_dir`, `cld sync --push`) | `cld/uploads/` |
| The sync record (`cld sync`) | `cld/sync/` |
| The plan and usage shown by bare `cld` | `cld/welcome/usage.json` |

The cache directory is the platform's usual one, found from the environment `cld` runs with,
the same way Go's `os.UserCacheDir` finds it:

| System | Cache directory | Without it |
| --- | --- | --- |
| Linux and other Unix systems | `$XDG_CACHE_HOME`, else `$HOME/.cache` | no cache |
| macOS | `$HOME/Library/Caches` (`XDG_CACHE_HOME` is not read) | no cache |
| Windows | `%LocalAppData%` (for example `C:\Users\me\AppData\Local`) | no cache |

A value that is not an absolute path is ignored (an `XDG_CACHE_HOME` that is not absolute falls
back to `$HOME/.cache`), so a cache is never written relative to the current directory. With no
cache directory, nothing is cached: uploads cannot resume, and the welcome screen asks for the
usage each time. Deleting the `cld` folder in the cache directory is always safe.

The configuration is not a cache: it stays in `~/.cloudinary-cli/` on every system
(`%USERPROFILE%\.cloudinary-cli\` on Windows), or `$CLOUDINARY_HOME`, where the old Python CLI
keeps it.

## Files only you can read

`cld` keeps secrets and private data in a few files: the saved configurations (`config.json`,
`cld-profiles.json`), sign-in tokens (`cld-tokens.json`), a `.env` file `cld init --env-file`
creates, and the caches above (the sync record, interrupted uploads, the plan and usage). Each
is readable by you alone, and so are the folders `cld` creates for them:

| System | File | Folder |
| --- | --- | --- |
| Linux and macOS | mode 0600 | mode 0700 |
| Windows | an access control list that gives full control to you, SYSTEM and Administrators, and to nobody else, inheriting nothing from the folder | the same, passed on to what is created inside it |

On Windows, SYSTEM (which backup and antivirus software run as) and Administrators (who can
take ownership of any file) keep access, as Windows and OpenSSH expect of a private file;
other users, Users, Authenticated Users and Everyone get none, even when the folder would give
it to them. A file is created that way before anything is written to it, and a rewrite replaces
it with a new one, so an older file that others could read is made private the next time `cld`
writes it. Folders that already exist are not changed.

A volume that keeps no access control lists (FAT and exFAT drives, some network shares) cannot
keep a file private, so `cld` does not write these files there, as it does not write them when
a mode cannot be set elsewhere: saving a configuration or tokens fails with `IO`; the sync record
and the state that lets an upload resume are not kept, with a warning; the plan and usage are
not cached. A `.env` file is still written, with the warning below.

`cld init --env-file` warns when the file it writes to can be read by other users. On Linux and
macOS that is a mode that lets group or others read it, and the fix is `chmod 600`; on Windows it
is an access control list that lets anyone else read it, and the warning names them and gives
an `icacls` command (the same for cmd and PowerShell, last in the warning so it runs as printed)
that leaves the file as private as `cld`'s own. The command is given only when the path has
nothing but letters, digits, spaces and `\ / : . _ - ~`; for any other path, which a shell might
read as code, the warning says what to change instead.

## Names that differ only in letter case or accents

Cloudinary keeps `photos/A.jpg` and `photos/a.jpg` as two assets. Most macOS and Windows disks
keep `A.jpg` and `a.jpg` as one file, and macOS also keeps a name with a precomposed `é` and the
same name with `e` and a combining accent as one file. Writing both would silently replace one
with the other. So:

- `cld sync` treats names that differ only in letter case as one, on every system, so a synced
  folder behaves the same wherever it is. When the remote side has a spelling the local side
  does not (or, on a pull, the spellings differ at all), every file and asset in that group is a
  conflict that names the others: nothing in it is downloaded, uploaded, replaced or deleted,
  even with `--force`. The rest of the folder is synced. Folders count too (`Photos/` and
  `photos/`).
- On macOS, whose disks (APFS and HFS+, in every variant) also treat differently encoded accents
  as one, `cld sync` applies the same rule to those names, comparing their canonical (NFD)
  forms. Planning and `--dry-run` never write anything, and read nothing, to decide this: it
  is the platform's rule (letter case needs no answer, since that rule applies everywhere).
- As a last check, `cld sync --pull` and `cld download` never write a new file over one the disk
  already has under another spelling, or one another program created while the download ran:
  that item fails with `CONFLICT` (in `sync`, action `conflict`), naming both, and the existing
  file is kept. The file is placed with a hard link, which cannot replace anything. On a disk
  without hard links (FAT, exFAT, some network shares) a rename is used instead, which can
  replace a file another program created at that name in the meantime: for `cld sync` the
  window is from its check, just before the rename, to the rename; for `cld download` it is the
  whole download, since `cld download` looks for an existing file before downloading and not
  again after.
- Known limit, for a later change: if `cld` is killed between placing a file with the hard link
  and removing the temporary name, the temporary file (`.cld-sync-*.tmp`, or `.cld-download-*`
  for `cld download`) is left as a second name for the downloaded file, as a killed download
  already leaves its partial temporary file. Both are hidden files: `cld sync --push -H` would
  upload them. Delete them by hand.
- `cld download` names the file that is really there: if `--to` (or the default name) is
  `x.png` and the disk holds `X.png`, the question, the write and the result all name `X.png`,
  and `--yes` replaces `X.png` under that name.
- `cld upload_dir` and `cld sync --push` upload what the disk holds: on a case-insensitive disk
  there is only ever one of `a.jpg` and `A.jpg`, so only one asset.

To fix a conflict, rename one of the assets in Cloudinary (or one of the local files) so the
names differ in more than letter case or accents.

## Names Windows cannot hold

On Windows, `cld sync --pull` and `cld download` refuse names Windows would not keep as a file:
the characters `< > : " | ? *`, a name ending with a dot or a space, and device names such as
`CON`, `NUL`, `AUX`, `COM1` or `nul.jpg` (Windows sends those bytes to a device and no file
appears). `cld sync` reports each as a conflict and pulls the rest; `cld download` fails with
`USAGE` and asks for `--to` with another name. A backslash in a remote name is refused on every
system.

## Commands cld prints

Tips, fixes and next actions often hold a command with a value in it: a public ID, a folder, a
cursor, a path or a configuration name, some of which come from the service. Each value is
written so that the command can be pasted into a shell and the value reaches `cld` as one
argument, with nothing in it run.

On Linux and macOS the command is written for a POSIX shell (bash, zsh, sh), as it always was: a
plain value as it is, anything else in single quotes.

On Windows a command may be pasted into Git Bash, PowerShell or cmd, and no one way of quoting
is right in all three. So `cld` writes a value as it is only when it is made of ASCII letters,
digits and `- _ . / :` (a value starting with `-` that has a `.` or `:` goes in quotes, since
PowerShell would split it), and otherwise in single quotes, which Git Bash and PowerShell read
literally. cmd has no single quotes: it passes them on as part of the value, which then reaches
`cld` as one argument with a quote at each end. That names nothing (a field list such as
`'public_id,tags'` is refused with `USAGE`, an ID or a configuration name is not found), and
nothing in it runs. It holds only because the value has nothing cmd acts on: none of
`& | < > ^ % ! "`, and no whitespace, which cmd would split the value at into arguments of
their own (any of which could be read as a flag). So `cld` also refuses a value with a space,
anything that ends a single-quoted string (`'`, PowerShell's curly quotes, and the backtick
too), a control or format character or a line break, a `\` at the end, and an empty value. For
any other value, such as a public ID with an `&`, a `'` or a space, `cld` prints no command: the
tip or fix says what to run in words, ending with "no command is shown because the value has
characters a shell on Windows could run", and a next action that would carry it is left out.
Use PowerShell or Git Bash to run the commands `cld` prints on Windows.

## Folders reached through a link

On macOS, `/tmp` and `/var` are links into `/private`. `cld sync` works on the folder a link
points to, and keys its record by that resolved path, so naming a folder through a link or
directly is the same folder. Messages name the folder as you typed it.

## For contributors: continuous integration

The Linux jobs run on every pull request and on every push to `main`. The macOS and Windows jobs
(build, vet, the Go tests, which also run the shell scripts' tests with that system's own shell
and tools, and the portable Python tests) run on pull requests only, to save runner time. A
direct push to `main` is therefore not checked on macOS or Windows, which is one more reason
`main` is protected and every change goes through a pull request.
