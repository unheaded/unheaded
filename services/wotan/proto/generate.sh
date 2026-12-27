#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
# Generate Go code from protobuf definitions

set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

# Add GOPATH/bin to PATH for protoc plugins. Split from the export so a failing
# `go env` is visible rather than silently producing PATH=$PATH:/bin.
GOPATH_BIN="$(go env GOPATH)/bin"
export PATH="${PATH}:${GOPATH_BIN}"

# Check if protoc is installed
if ! command -v protoc &> /dev/null; then
    echo "protoc not found. Please install protobuf compiler."
    echo "  MacOS: brew install protobuf"
    echo "  Linux: apt-get install -y protobuf-compiler"
    exit 1
fi

# Check if protoc-gen-go is installed
if ! command -v protoc-gen-go &> /dev/null; then
    echo "protoc-gen-go not found. Installing..."
    go install google.golang.org/protobuf/cmd/protoc-gen-go    # the version go.mod names
fi

# Check if protoc-gen-go-grpc is installed
if ! command -v protoc-gen-go-grpc &> /dev/null; then
    echo "protoc-gen-go-grpc not found. Installing..."
    # A module of its own, so not in go.mod: the version the .pb.go files name.
    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.1
fi

echo "Generating Go code from protobuf..."

protoc --go_out=. --go_opt=paths=source_relative \
       --go-grpc_out=. --go-grpc_opt=paths=source_relative \
       chat.proto topic.proto replication.proto

# Prepend SPDX header to every generated .pb.go file. protoc-gen-go does not
# support a header template, so we post-process. Idempotent: skips files that
# already start with the SPDX line.
SPDX_LINE="// SPDX-License-Identifier: GPL-3.0-or-later"
for f in *.pb.go; do
    if ! grep -q "SPDX-License-Identifier" <<<"$(head -n 1 "$f")"; then
        # In place: a mktemp file moved over it would leave it 0600.
        sed -i "1i ${SPDX_LINE}" "$f"
        echo "  + injected SPDX header into $f"
    fi
done

# protoimpl's raw-descriptor lines use unsafe.Slice/StringData, which gosec
# flags as G103 and CI fails on. Regenerating without this dropped the
# annotation from topic.pb.go once (a6a61d3c). Idempotent.
NOSEC=" // #nosec G103 -- protoc-gen-go generated protoimpl code, not hand-written"
sed -i -E "/unsafe\.Slice\(unsafe\.StringData\(/{/#nosec G103/!s|\$|${NOSEC}|}" *.pb.go

echo "Done! Generated files:"
ls -lh *.pb.go
