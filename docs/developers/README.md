# Developer guide

[Architecture](../../ARCHITECTURE.md) · [Milestones](milestones.md) · [Toolchain](toolchain.md)

| Package | Owns |
|---|---|
| `cmd/syncbinder` | The server program |
| `internal/nauthilus` | Checks of passwords, app passwords and access tokens with Nauthilus |
| `internal/clientcreds` | SyncBinder's own access token for Nauthilus |
| `internal/proxyproto` | The PROXY header of a Director |
| `internal/gate` | Bounds on work done at once |
| `internal/yamlsrc` | Strict reading of YAML with positions |

The packages for the data model and the protocols follow with milestone 1.
