package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// hostileDirName is a directory name that runs a command when it is interpolated
// into a shell string, even inside double quotes.
const hostileDirName = `pkg "q" $(touch injected) & x`

const stubDownloadAndPlatform = `
const fs = require('fs');
const https = require('https');
https.get = (url, callback) => {
  const response = fs.createReadStream(process.env.LAST9_TEST_ARCHIVE);
  response.statusCode = 200;
  process.nextTick(() => callback(response));
  return { on() { return this; } };
};
if (process.env.LAST9_TEST_PLATFORM) {
  Object.defineProperty(process, 'platform', { value: process.env.LAST9_TEST_PLATFORM });
}
`

func TestNpmInstallerExtractsIntoPathsWithShellSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	for _, tc := range []struct {
		name, platform, binary, tool string
		archive                      func(t *testing.T, path, member string)
		relativeTmp                  bool
	}{
		{name: "tar.gz", binary: "last9-mcp-server", tool: "tar", archive: writeTarGz},
		{name: "zip", platform: "win32", binary: "last9-mcp-server.exe", tool: "unzip", archive: writeZip},
		{name: "tar.gz relative tmpdir", binary: "last9-mcp-server", tool: "tar", archive: writeTarGz, relativeTmp: true},
		{name: "zip relative tmpdir", platform: "win32", binary: "last9-mcp-server.exe", tool: "unzip", archive: writeZip, relativeTmp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath(tc.tool); err != nil {
				t.Skipf("%s is unavailable", tc.tool)
			}
			root := t.TempDir()
			pkg := filepath.Join(root, hostileDirName)
			// A relative tmpdir starting with "-" must reach the extractor as a path, not an option.
			tmpName := "-tmp " + hostileDirName
			tmp := filepath.Join(root, tmpName)
			tmpEnv := tmp
			if tc.relativeTmp {
				tmpEnv = tmpName
			}
			for _, dir := range []string{filepath.Join(pkg, "bin"), filepath.Join(pkg, "dist"), tmp} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			copyFile(t, "package.json", filepath.Join(pkg, "package.json"))
			copyFile(t, filepath.Join("bin", "download-binary.js"), filepath.Join(pkg, "bin", "download-binary.js"))
			// A stale binary from an earlier install must be replaced.
			installed := filepath.Join(pkg, "dist", tc.binary)
			if err := os.WriteFile(installed, []byte("stale"), 0o644); err != nil {
				t.Fatal(err)
			}

			archive := filepath.Join(t.TempDir(), "release")
			tc.archive(t, archive, tc.binary)
			stub := filepath.Join(t.TempDir(), "stub.js")
			if err := os.WriteFile(stub, []byte(stubDownloadAndPlatform), 0o644); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(node, "--require", stub, filepath.Join(pkg, "bin", "download-binary.js"))
			cmd.Dir = root
			cmd.Env = append(os.Environ(),
				// os.tmpdir() reads TMPDIR on Unix and TEMP on Windows.
				"TMPDIR="+tmpEnv,
				"TEMP="+tmpEnv,
				"LAST9_TEST_ARCHIVE="+archive,
				"LAST9_TEST_PLATFORM="+tc.platform,
			)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("installer failed: %v\n%s", err, output)
			}

			for _, dir := range []string{root, pkg, filepath.Join(pkg, "dist"), tmp} {
				if _, err := os.Stat(filepath.Join(dir, "injected")); err == nil {
					t.Fatalf("a shell ran the directory name: %s/injected exists", dir)
				}
			}
			got, err := os.ReadFile(installed)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "binary" {
				t.Fatalf("installed binary = %q, want the archive's member", got)
			}
			if tc.platform == "" {
				info, err := os.Stat(installed)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm()&0o111 == 0 {
					t.Fatalf("installed binary mode = %v, want executable", info.Mode())
				}
			}
			if leftovers, _ := os.ReadDir(tmp); len(leftovers) != 0 {
				t.Fatalf("temporary archive not removed: %v", leftovers)
			}
		})
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTarGz(t *testing.T, path, member string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := []byte("binary")
	if err := tw.WriteHeader(&tar.Header{Name: member, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	closeAll(t, tw, gz)
}

func writeZip(t *testing.T, path, member string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	w, err := zw.Create(member)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("binary")); err != nil {
		t.Fatal(err)
	}
	closeAll(t, zw)
}

func closeAll(t *testing.T, closers ...io.Closer) {
	t.Helper()
	for _, c := range closers {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
