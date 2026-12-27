## Summary

<!-- Briefly describe what changed and why. -->

## Verification

- [ ] `gofmt -w .` and `go vet ./...`
- [ ] `go test -race -count=1 ./...`
- [ ] Verified stdout/stderr separation and stable exit codes
- [ ] Verified credential/route isolation (OpenAPI keys only on `/api/v1/*`, no mixed auth headers, no secret leaks)
- [ ] Verified no internal/private hostnames or hardcoded test endpoints were introduced
