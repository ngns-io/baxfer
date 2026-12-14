#!/bin/bash

# Set credentials
export SFTP_PRIVATE_KEY=/path/to/private_key
# or
export SFTP_PASSWORD=your_password

# The server's host key must be in ~/.ssh/known_hosts, or in this file
# (see "Server host key verification" in the README)
# export SFTP_KNOWN_HOSTS=/path/to/known_hosts

# Upload files
baxfer upload \
    --provider sftp \
    --sftp-host backup.example.com \
    --sftp-user backupuser \
    --sftp-path /backups \
    /path/to/local/backups