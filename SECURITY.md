# Security Policy

## Supported Versions

riff is a `0.x` project. Security fixes are only provided for the latest
release. Older releases are not supported for security updates, and fixes are
not backported.

If you run riff in production, keep your instance updated to the latest
release.

## Reporting a Vulnerability

Please report security issues privately by email: `venom@1une.cc`

> This address replaces the upstream Memos one (`dev@usememos.com`), which was
> inherited with the fork and reached a maintainer who has nothing to do with
> this project. A report sent there is a report that is never read.

Do not open public GitHub issues, discussions, or pull requests for suspected
vulnerabilities.

Please include:

- A clear description of the issue
- Steps to reproduce
- Affected version or commit
- Deployment details that matter to reproduction
- Your assessment of impact

We will review reports as time permits and fix valid issues in regular
releases.

## Disclosure and CVEs

riff is self-hosted software and is still in the `0.x` stage. At this stage, we
do not run a formal disclosure program, publish separate security advisories
for every issue, or request CVE IDs.

Security fixes may be shipped directly in normal releases or noted briefly in
release notes and changelogs.

## Self-Hosted Deployment Notes

The security posture of a riff instance depends heavily on how it is deployed
and operated. In particular:

- Keep riff updated
- Put it behind a properly configured reverse proxy when exposed to the
  internet. The bundled Caddy configuration (`scripts/Caddyfile`) serves
  PocketBase's own API and admin UI at the host root (`/_/`, `/api`) as well as
  the module surfaces (`/forum`, `/wiki`); a deployment that puts a static site
  at the root instead must keep those prefixes proxied to riff.
- Require authentication for any non-public deployment
- Use TLS in production
- Limit access to trusted users and administrators
- The forum and the wiki are separate applications mounted by the same binary.
  Both inherit the instance's authentication, so an operator who wants the
  forum closed must say so in the forum's own settings — the modules are not
  separately addressable at the network layer.

Reports that depend entirely on intentionally unsafe deployment choices,
unsupported local patches, or administrator actions may be treated as
deployment issues rather than product vulnerabilities.
