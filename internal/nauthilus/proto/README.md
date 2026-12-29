# Nauthilus API definitions

Copies of the Nauthilus gRPC definitions that SyncBinder calls, unchanged.

- Source: the Nauthilus repository (GPL-3.0), release v4.3.5, files `api/auth/v1/auth.proto` and `api/common/v1/common.proto`.
- Generated Go code: `internal/nauthilus/authv1` and `internal/nauthilus/commonv1`, with `make generate-proto` and the pinned generators in `tools/versions.mk`.
- `make check-proto` (part of the guardrails) checks the SHA-256 of these files and of the generated code (`SHA256SUMS`), the generator versions named in the generated code and, with the pinned generators installed, regenerates and compares. `make generate-proto` regenerates and records the sums. Update the copies only in a change of their own, together with the release named above.

SyncBinder does not depend on the Nauthilus module.
