// Package agentbin holds the Linux agent inside the salvo program. `make`
// builds the agent for both architectures and puts the compressed files into
// the bin folder before it builds the CLI. So one salvo binary can set up a
// server of either architecture without a download.
package agentbin

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"strings"
)

//go:embed bin
var files embed.FS

// Version is the version of the embedded agent, or "" when this build has
// none. The engine replaces the agent on a server when its version differs.
func Version() string {
	data, err := files.ReadFile("bin/VERSION")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// GetGzip returns the agent program for linux/<arch>, gzip compressed.
func GetGzip(arch string) ([]byte, error) {
	data, err := files.ReadFile("bin/salvo-agent-linux-" + arch + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this build of salvo has no agent for %s. Build it with `make`", arch)
	}
	return data, nil
}

// Get returns the agent program for linux/<arch>.
func Get(arch string) ([]byte, error) {
	data, err := GetGzip(arch)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}
