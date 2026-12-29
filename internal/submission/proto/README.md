# SwitchPost submission contract

A copy of the gRPC definition by which SyncBinder hands mails to SwitchPost, unchanged.

- Source: the SwitchPost repository (GPL-3.0), release 0.3.1, file `internal/relay/proto/switchpost/submission/v1/submission.proto`.
- Generated Go code: `internal/submission/submissionv1`.
- `make generate-proto` and `make check-proto` treat it like the [definitions of Nauthilus](../../nauthilus/proto/README.md), which also hold the sums of these files.

SyncBinder does not depend on the SwitchPost module.
