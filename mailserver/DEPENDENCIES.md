# Dependencies of the mail server

The mail server is our own code on the Go standard library (`docs/MAILSERVER.md`, section 0, principle 1).

All of the following are **dependencies**:

- every module in `go.mod`, `golang.org/x/...` included;
- every base image other than an official minimal one;
- every system package;
- every data file we did not write.

Each dependency is asked for with `nx ask` before it is added. The question gives the name, the version, why the standard library does not do it, the licence, the maintainers, the release date and the advisories. **The default answer is no.**

`internal/depspolicy` holds the test that keeps this file honest. `go test ./...` fails when:

- `go.mod` requires a module that has no row below;
- a row's version differs from the one in `go.mod`;
- a row names a module that `go.mod` does not require;
- `go.sum` names a module that has no row.

## Approved modules

| Module | Version | Licence | Why the standard library does not do it | Approved |
|---|---|---|---|---|
