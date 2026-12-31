# Security policy

Station can start and stop Claude Code sessions on the machines it is installed on, so a flaw in it can matter a lot.

## Reporting a vulnerability

Report it privately through [**Report a vulnerability**](https://github.com/Spanwire/station/security/advisories/new) on this repository's Security tab, or by email to **security@spanwire.app**. Please do not open a public issue for it.

This covers the `station` binary and the packages each release ships: the archives, the `.deb` packages and the Homebrew cask. A vulnerability in Spanwire itself, the hub a station connects to, goes to security@spanwire.app as well.

Helpful in a report: the station's version (`station version`), the system it runs on, how it was installed, and the steps that show the problem.

You get an answer within seven days. Once a fix is released, the advisory is published and names you, unless you would rather not be named.

## Supported versions

Security fixes go into a new release, and only the newest release gets them. There are no backports to older versions.

| Version        | Security fixes                    |
| -------------- | --------------------------------- |
| newest release | yes                               |
| anything older | no: upgrade to the newest release |

## What each release carries

Each [release](https://github.com/Spanwire/station/releases) has an SBOM (CycloneDX) next to every archive, `station_X.Y.Z_<os>_<arch>.tar.gz.cdx.json`: the Go modules in that binary and the Go version it was built with. A `.deb` package holds the same binary as the Linux archive of its architecture. With them you can tell whether a published vulnerability is in the version you run.

Every file in `checksums.txt` carries a build provenance attestation: how, from which commit and by which workflow it was built. Check a download with the [GitHub CLI](https://cli.github.com/):

```sh
gh attestation verify station_X.Y.Z_linux_amd64.tar.gz --repo Spanwire/station
```

## How this repository watches for vulnerabilities

- Dependabot alerts and security updates: a pull request for a fixed version as soon as an advisory is known; patch and minor bumps merge by themselves once CI is green.
- Secret scanning with push protection: a pushed token is refused.
- CodeQL code scanning on every pull request and weekly, from the [shared workflow](https://github.com/Marceltov/engineering-conventions/blob/main/.github/workflows/codeql.yml) of Marcel Bruckner's engineering conventions, which leaves out only the tests (`*_test.go`).
- A daily audit with `govulncheck` of the code on `main` and of the newest release's binary, and with `npm audit` of the packages in the image driven sessions run in (`.github/workflows/audit.yml`).
