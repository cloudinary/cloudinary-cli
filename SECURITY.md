# Security

## Reporting a vulnerability

Please report a security problem in `cld` privately, not in a public issue.

- **On GitHub (preferred):** open this repository's **Security** tab and choose **Report a
  vulnerability**. This uses GitHub's private vulnerability reporting: only you and the
  maintainers see the report.
- **Without GitHub:** open a ticket at https://support.cloudinary.com and mark it as a
  security issue.

Use these private channels for anything security-sensitive. A public issue is for regular bugs
and feature requests.

### What to include

- the output of `cld --version`, and your operating system and how you installed `cld`;
- a minimal way to reproduce the problem: the command you ran and what it did;
- the impact you believe it has;
- a suggested fix, if you have one.

Never include real credentials, API secrets, tokens or a `CLOUDINARY_URL` that carries a
secret. Replace them with made-up values; if a reproduction needs an account, say so and we
will ask for what we need.

### What happens next

We acknowledge your report and keep you informed as we investigate and fix it. A fix ships as
a new, patched version of `cld`. Its changelog entry notes the security change without the
details of how to exploit it, so that users can upgrade first. Please allow us reasonable time
to release a fix before you disclose the problem publicly.

## Supported versions

Security fixes go into the latest release. During the beta, only the latest beta is
supported: upgrade to it before reporting, and to get a fix.

## What cld sends

[docs/data-sent.md](docs/data-sent.md) lists every request `cld` makes beyond the one you asked
for, and how to turn agent attribution off.
