package image

import (
	"archive/tar"
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestUntar(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	entries := []struct {
		header  *tar.Header
		content string
	}{
		{header: &tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755}},
		{header: &tar.Header{Name: "etc/hostname", Typeflag: tar.TypeReg, Mode: 0644}, content: "metal\n"},
		{header: &tar.Header{Name: "etc/os-release", Typeflag: tar.TypeSymlink, Linkname: "hostname", Mode: 0777}},
		{header: &tar.Header{Name: "etc/hostname-hardlink", Typeflag: tar.TypeLink, Linkname: "etc/hostname"}},
	}
	for _, entry := range entries {
		entry.header.Size = int64(len(entry.content))
		if err := tw.WriteHeader(entry.header); err != nil {
			t.Fatal(err)
		}
		if entry.content != "" {
			if _, err := tw.Write([]byte(entry.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	destination := t.TempDir()
	if err := untar(&buf, destination); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(filepath.Join(destination, "etc/hostname"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "metal\n" {
		t.Errorf("unexpected file content: %q", content)
	}

	target, err := os.Readlink(filepath.Join(destination, "etc/os-release"))
	if err != nil {
		t.Fatal(err)
	}
	if target != "hostname" {
		t.Errorf("unexpected symlink target: %q", target)
	}

	fileInfo, err := os.Stat(filepath.Join(destination, "etc/hostname"))
	if err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Stat(filepath.Join(destination, "etc/hostname-hardlink"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(fileInfo, linkInfo) {
		t.Error("expected hardlink to point to the same file")
	}
}

func TestUntarRejectsPathTraversal(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0644, Size: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	destination := t.TempDir()
	if err := untar(&buf, destination); err == nil {
		t.Fatal("expected error for path traversal")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(destination), "evil")); !os.IsNotExist(err) {
		t.Fatal("expected no file to be written outside destination")
	}
}

func TestCheckMD5(t *testing.T) {
	testfile := "/tmp/testmd5"
	testfileMD5 := "/tmp/testmd5.md5"
	content := []byte("This is testcontent")
	err := os.WriteFile(testfile, content, os.ModePerm) // nolint:gosec
	if err != nil {
		t.Error(err)
	}

	cmd := exec.Command("md5sum", testfile)
	md5Content, err := cmd.Output()
	if err != nil {
		t.Error(err)
	}
	md5, err := os.Create(testfileMD5)
	if err != nil {
		t.Error(err)
	}
	_, err = md5.Write(md5Content)
	if err != nil {
		t.Error(err)
	}
	md5.Close()

	defer os.Remove(testfile)
	defer os.Remove(testfileMD5)

	matches, err := NewImage(slog.Default()).checkMD5(testfile, testfileMD5)
	if err != nil {
		t.Error(err)
	}
	if !matches {
		t.Error("expected md5 matches, but didn't")
	}

}
