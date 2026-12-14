#!/bin/bash
export RUN_INTEGRATION_TESTS=true
export SFTP_HOST=your-sftp-server
export SFTP_USER=your-username
export SFTP_PATH=/path/on/server
export SFTP_PORT=22
# known_hosts file containing the server's host key (defaults to ~/.ssh/known_hosts)
# export SFTP_KNOWN_HOSTS=/path/to/known_hosts
# Choose one authentication method:
export SFTP_PRIVATE_KEY=/path/to/private/key
# OR
# export SFTP_PASSWORD=your-password

go test -v ./test/integration -run ".*SFTP.*"