# Testing Instructions for Baxfer

## Running Tests

1. Run all tests:
   ```
   go test ./...
   ```

2. Run tests with verbose output:
   ```
   go test -v ./...
   ```

3. Run tests for a specific package:
   ```
   go test -v ./pkg/storage
   ```

4. Run a specific test:
   ```
   go test -v ./pkg/storage -run TestUpload
   ```

5. Run tests with coverage:
   ```
   go test -coverprofile=coverage.out ./...
   go tool cover -html=coverage.out
   ```

## Writing New Tests

1. Create test files with the naming convention `*_test.go`.
2. Use table-driven tests for functions with multiple scenarios.
3. Use mocks for external dependencies (like uploaders and loggers).
4. Aim for high code coverage, especially for critical functions.

## Continuous Integration

1. GitHub Actions runs lint, the tests (with the race detector) and a build on every push to `main` and every pull request.
2. The Test job's summary page shows total test coverage, with a breakdown by function.

## Best Practices

1. Write tests before implementing new features (Test-Driven Development).
2. Update tests when modifying existing functionality.
3. Use meaningful test names that describe the scenario being tested.
4. Keep tests independent and idempotent.
5. Use test fixtures for complex input data.
6. Regularly run the entire test suite locally before pushing changes.

## Maintaining Tests

1. Regularly review and update tests to ensure they remain relevant.
2. Remove or update obsolete tests when functionality changes.
3. Refactor tests to reduce duplication and improve readability.
4. Periodically run tests with race detection:
   ```
   go test -race ./...
   ```

## Integration Tests

1. Create a separate package for integration tests (e.g., `integrationtest`).
2. Use environment variables to control whether integration tests run:
   ```
   RUN_INTEGRATION_TESTS=1 go test ./integrationtest
   ```
3. Ensure integration tests clean up any resources they create.

To run the SFTP integration tests, you would set these environment variables:

```bash
export RUN_INTEGRATION_TESTS=true
export SFTP_HOST=your-sftp-server
export SFTP_USER=your-username
export SFTP_PATH=/path/on/server
export SFTP_PRIVATE_KEY=/path/to/private/key
# or
export SFTP_PASSWORD=your-password
export SFTP_PORT=22  # optional, defaults to 22
export SFTP_KNOWN_HOSTS=/path/to/known_hosts  # optional, defaults to ~/.ssh/known_hosts; must contain the server's host key

go test -v ./test/integration
```

## Acceptance Tests

`test/acceptance/Invoke-BaxferAcceptanceTest.ps1` tests a built baxfer executable end to end against one real provider, the way a backup job uses it. Use it to check a release build, especially the Windows build, before tagging a release.

For each provider it checks:

- the executable runs and, with `-ChecksumFile`, matches the release checksums
- `--logfile` works before and after the subcommand
- upload, including `.BAK` files and nested folders, while non-backup files are left out
- files that haven't changed are skipped, and a changed file is uploaded again
- `--compress`
- downloads match the originals, a failed download leaves an existing file untouched, and a successful one replaces it
- peak memory while uploading a large file (200 MB by default) with the progress bar
- stopping baxfer mid-upload, as Task Scheduler's End does, stores nothing under the real key
- prune rejects a negative `--age`, and deletes only backup files under the given folder (`--dry-run` lists them first)
- for SFTP, an unknown host key is refused

**Use a test bucket or SFTP folder, never a production one.** Everything the tests create goes under `baxfer-acceptance/<run id>/`, and the script deletes it with `baxfer prune` when it finishes.

### Running it on Windows Server

1. Copy the release's `baxfer_windows_amd64.exe` and `checksums_sha256.txt` to the server. Rename the executable to `baxfer.exe` and put it in `C:\Program Files\baxfer\`.
2. Copy the script to the server. A copy downloaded from the internet is blocked by the default execution policy until you unblock it:
   ```powershell
   Unblock-File .\Invoke-BaxferAcceptanceTest.ps1
   ```
3. Set the provider's credential variables (see the README), or let the script prompt for them. Prompted values are kept for that PowerShell process only and cleared at the end.
4. Run it once per provider, for example:
   ```powershell
   .\Invoke-BaxferAcceptanceTest.ps1 -Provider s3 -Bucket baxfer-test -Region us-west-2 -ChecksumFile .\checksums_sha256.txt
   .\Invoke-BaxferAcceptanceTest.ps1 -Provider sftp -SftpHost backup.example.com -SftpUser backup -SftpPath /srv/baxfer-test -KnownHostsFile C:\ProgramData\baxfer\known_hosts
   ```
   Add `-WhatIf` to run only the read-only checks and see what would be uploaded and deleted. `Get-Help .\Invoke-BaxferAcceptanceTest.ps1 -Full` lists every parameter.

The script prints a PASS, FAIL, WARN or SKIP line for each check. It exits with code 1 if anything failed. The transcript, `results.csv` and every baxfer log and output file are saved under `C:\ProgramData\baxfer\acceptance-tests\<run id>\`.

It runs on Windows PowerShell 5.1, which is built into Windows Server 2016 to 2025, and on PowerShell 7 on any OS. On macOS and Linux, pass `-BaxferPath`; those platforms can't report baxfer's peak memory, so that check is a WARN there.

Notes:

- **Interrupted upload:** this check reports WARN (inconclusive) if the upload finishes before baxfer is stopped. Raise `-LargeFileMB` or lower `-KillAfterSeconds`.
- **Leftovers from the interrupted upload:**
  - S3 and R2 keep the incomplete multipart upload, and B2 keeps the unfinished large file, until a bucket lifecycle rule removes it.
  - B2 also keeps hidden file versions.
  - On SFTP, empty folders remain under the run's prefix.
- **Clocks:** if the unchanged-files check reports that everything was uploaded again, the provider's clock may be behind this machine's.

## Performance Tests

1. Use benchmarks for performance-critical code:
   ```go
   func BenchmarkUpload(b *testing.B) {
       // Setup
       for i := 0; i < b.N; i++ {
           // Run the function being benchmarked
       }
   }
   ```
2. Run benchmarks:
   ```
   go test -bench=. ./...
   ```

Remember to update this document as the project evolves and new testing requirements emerge.
