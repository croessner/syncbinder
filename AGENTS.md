# Working on SyncBinder

- Read [POLICY.md](POLICY.md) and the relevant part of [ARCHITECTURE.md](ARCHITECTURE.md). The [developer guide](docs/developers/README.md) names the packages and who owns what.
- For protocol behavior, follow the [RFC review checklist](.agents/skills/syncbinder-rfc-review/SKILL.md). Cite the relevant section and test observable results. Before a release, go through the whole server with it.
- Inspect the current checkout and existing changes first. Keep unrelated work intact.
- Check sources before guessing. Ask one focused question when ambiguity changes observable behavior, permissions or data safety. State small reversible assumptions and proceed.
- Choose the simplest change that satisfies the request. Avoid speculative abstractions, unrelated refactors and new dependencies without a concrete benefit.
- Keep project text in English. Update affected examples, diagrams and tests together. Mark proposals and unverified integrations explicitly.
- Run `make guardrails` before a change is finished. Verify the changed path and a failure case. Report what passed, what was skipped and why.
- Run `make install-hooks` once in a new checkout. Never bypass the hook that refuses secrets and private data.
- Everything that belongs to one environment goes into `scratch/`, which Git ignores: host names, addresses, deployment files, notes, credentials.
