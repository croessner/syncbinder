# Engineering toolchain

Every change runs through the same Make targets locally and in GitHub Actions. Read-only checks never modify the checkout.

## Prerequisites

Install exactly the versions pinned in [`tools/versions.mk`](../../tools/versions.mk). `make check-tools` prints the effective versions and fails on any difference.

| Tool | Used by |
|---|---|
| Go, golangci-lint | everything |
| actionlint, ShellCheck | `make check-workflows`, `make check-scripts` |
| govulncheck, Syft | `make govulncheck`, `make sbom` |
| Docker | `make pgtest`, `make alert-rules`, `make image` |
| protoc and its Go plugins | `make generate-proto` only |
| GNU Make 3.81 or newer, Bash, Python 3, Git | scripts |

## Targets

| Target | Behavior |
|---|---|
| `make build` | Builds every program under `cmd/` into `bin/`. `VERSION=1.2.3` embeds the version; without it the programs report `dev`. |
| `make test`, `make race` | Unit tests, without and with the race detector |
| `make pgtest` | The tests that need PostgreSQL, against a throwaway server without network |
| `make alert-rules` | Checks and tests the [alert rules](../../contrib/prometheus/syncbinder-alerts.yml) for Prometheus |
| `make fuzz` | Every fuzz target for `FUZZTIME` each |
| `make guardrails` | All read-only checks. Required before a change is finished. |
| `make toolchain-selftest` | Injects one defect after the other into a copy and expects the matching check to fail |
| `make release-guardrails` | Builds and verifies a release candidate. Publishes nothing. |
| `make fix` | The only target besides the generators that rewrites files |

## Private data

`make install-hooks` installs Git hooks that check every commit, its message and every push with [`check-private.sh`](../../scripts/check-private.sh). It refuses common forms of secrets, and the private names listed in `scratch/private-patterns.txt`, one regular expression per line. That list stays out of Git, because it would publish what it protects; the hooks fail without it. Whoever has no private names creates an empty file. CI checks the forms of secrets only.
