# Contributing

A useful bug report has the rule, the `_bucket` lines of its metric, and what bucketbound printed. Remove
private names first.

```sh
gofmt -l .
go vet ./...
go test ./...
./tools/faults.sh
```

- A change to a verdict needs a test against the Prometheus engine. See `engine_test.go`.
- What bucketbound cannot follow must be printed as NOT CHECKED, never skipped.
- After a change to the output, update `examples/*-output.txt` and the pictures.
- New dependencies need a good reason.
