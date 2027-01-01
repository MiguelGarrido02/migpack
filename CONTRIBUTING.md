# Contributing

migpack is at an early stage; the [plan](docs/PLAN.md) says what is being built and in which
order. Issues and discussion are welcome before code, especially for anything outside the
current phase.

## Development

Requires Go 1.27 or newer.

```bash
make check   # gofmt, go vet and the tests — what CI runs
make build   # binaries into bin/
```

## Conventions

- Code, comments and documentation are in English.
- `pkg/planner` stays pure: no I/O, no Kubernetes, no clocks. Everything it needs is passed
  in, so the simulator, the controller and the tests drive the same code.
- Every policy change comes with an experiment or a test that compares it with first-fit.
- A decision that is hard to reverse gets an ADR in `docs/adr/`.
- Commit messages start with an imperative summary and explain why in the body.
