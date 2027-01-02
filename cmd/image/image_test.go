package image

import (
	"archive/tar"
	"bytes"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestUntar(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	// ACL for user::rw-, user:12345:r--, group::r--, mask::r--, other::r--.
	aclAccess, err := hex.DecodeString("0200000001000600ffffffff020004003930000004000400ffffffff10000400ffffffff20000400ffffffff")
	if err != nil {
		t.Fatal(err)
	}

	entries := []struct {
		header  *tar.Header
		content string
	}{
		{header: &tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755}},
		{header: &tar.Header{
			Name:     "etc/private/",
			Typeflag: tar.TypeDir,
			Mode:     0700,
			PAXRecords: map[string]string{
				"SCHILY.xattr.user.test": "directory",
			},
		}},
		{header: &tar.Header{
			Name:     "etc/hostname",
			Typeflag: tar.TypeReg,
			Mode:     0644,
			PAXRecords: map[string]string{
				"SCHILY.xattr.user.test":               "file",
				"SCHILY.xattr.system.posix_acl_access": string(aclAccess),
			},
		}, content: "metal\n"},
		{header: &tar.Header{Name: "etc/os-release", Typeflag: tar.TypeSymlink, Linkname: "hostname", Mode: 0777}},
		{header: &tar.Header{Name: "etc/hostname-hardlink", Typeflag: tar.TypeLink, Linkname: "etc/hostname"}},
		{header: &tar.Header{Name: "etc/private/os-release", Typeflag: tar.TypeSymlink, Linkname: "../os-release", Mode: 0777}},
		{header: &tar.Header{Name: "etc/private/hostname-hardlink", Typeflag: tar.TypeLink, Linkname: "etc/hostname"}},
		// The symlink creates "late" implicitly, then the directory entry sets its mode.
		{header: &tar.Header{Name: "late/link", Typeflag: tar.TypeSymlink, Linkname: "../etc/hostname", Mode: 0777}},
		{header: &tar.Header{Name: "late/", Typeflag: tar.TypeDir, Mode: 0700}},
	}
	uid, gid := os.Geteuid(), os.Getegid()
	if uid == 0 {
		// Use a non-root owner to verify that ownership is actually applied.
		uid, gid = 12345, 12345
	}
	modTime := time.Date(2020, time.January, 2, 3, 4, 5, 0, time.UTC)
	for _, entry := range entries {
		entry.header.Uid = uid
		entry.header.Gid = gid
		entry.header.ModTime = modTime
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
	if err := untar(slog.Default(), &buf, destination); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(filepath.Join(destination, "etc/hostname"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "metal\n" {
		t.Errorf("unexpected file content: %q", content)
	}

	hostnamePath := filepath.Join(destination, "etc/hostname")
	checkXattr(t, hostnamePath, "user.test", []byte("file"))
	checkXattr(t, hostnamePath, "system.posix_acl_access", aclAccess)
	checkXattr(t, filepath.Join(destination, "etc/private"), "user.test", []byte("directory"))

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

	for _, dir := range []string{"etc/private", "late"} {
		dirInfo, err := os.Stat(filepath.Join(destination, dir))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := dirInfo.Mode().Perm(), os.FileMode(0700); got != want {
			t.Errorf("unexpected mode for directory %q: got %o, want %o", dir, got, want)
		}
	}

	ownership := []struct {
		path    string
		symlink bool
	}{
		{path: "etc/private"},
		{path: "late"},
		{path: "etc/hostname"},
		{path: "etc/private/hostname-hardlink"},
		{path: "etc/os-release", symlink: true},
		{path: "etc/private/os-release", symlink: true},
		{path: "late/link", symlink: true},
	}
	for _, entry := range ownership {
		path := filepath.Join(destination, entry.path)
		checkOwnership(t, path, uid, gid, entry.symlink)
		checkModTime(t, path, modTime, entry.symlink)
	}
}

func checkModTime(t *testing.T, path string, want time.Time, symlink bool) {
	t.Helper()

	statFunc := os.Stat
	if symlink {
		statFunc = os.Lstat
	}
	info, err := statFunc(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.ModTime(); !got.Equal(want) {
		t.Errorf("%s: unexpected modification time: got %s, want %s", path, got, want)
	}
}

func checkXattr(t *testing.T, path, name string, want []byte) {
	t.Helper()

	size, err := unix.Getxattr(path, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, size)
	size, err = unix.Getxattr(path, name, got)
	if err != nil {
		t.Fatal(err)
	}
	got = got[:size]
	if !bytes.Equal(got, want) {
		t.Errorf("%s: unexpected xattr %q: got %x, want %x", path, name, got, want)
	}
}

func checkOwnership(t *testing.T, path string, uid, gid int, symlink bool) {
	t.Helper()

	statFunc := os.Stat
	if symlink {
		statFunc = os.Lstat
	}
	info, err := statFunc(path)
	if err != nil {
		t.Fatal(err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s: unexpected file info type %T", path, info.Sys())
	}
	if got, want := int(stat.Uid), uid; got != want {
		t.Errorf("%s: unexpected owner: got %d, want %d", path, got, want)
	}
	if got, want := int(stat.Gid), gid; got != want {
		t.Errorf("%s: unexpected group: got %d, want %d", path, got, want)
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
	if err := untar(slog.Default(), &buf, destination); err == nil {
		t.Fatal("expected error for path traversal")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(destination), "evil")); !os.IsNotExist(err) {
		t.Fatal("expected no file to be written outside destination")
	}
}

func TestUntarHardlinkKeepsSetuid(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	data := tarball(t,
		&tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0755, Uid: uid, Gid: gid},
		&tar.Header{Name: "bin/foo", Typeflag: tar.TypeReg, Mode: 0o4755, Uid: uid, Gid: gid},
		&tar.Header{Name: "bin/bar", Typeflag: tar.TypeLink, Linkname: "bin/foo", Uid: uid, Gid: gid},
	)
	destination := t.TempDir()
	if err := untar(slog.Default(), bytes.NewReader(data), destination); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/foo", "bin/bar"} {
		info, err := os.Stat(filepath.Join(destination, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSetuid == 0 {
			t.Errorf("%s: setuid bit was cleared, mode is %s", name, info.Mode())
		}
	}
}

func TestUntarSkipsUnsupportedXattrs(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	// Linux refuses user.* xattrs on symlinks with EPERM.
	data := tarball(t,
		&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "target", Mode: 0777, Uid: uid, Gid: gid,
			PAXRecords: map[string]string{"SCHILY.xattr.user.test": "symlink"}},
	)
	destination := t.TempDir()
	if err := untar(slog.Default(), bytes.NewReader(data), destination); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "link")); err != nil {
		t.Fatal(err)
	}
}

func TestIsMountPoint(t *testing.T) {
	for path, want := range map[string]bool{
		"/proc":      true,
		t.TempDir():  false,
		"/proc/self": false,
	} {
		got, err := isMountPoint(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("isMountPoint(%q) = %t, want %t", path, got, want)
		}
	}
}

func tarball(t *testing.T, headers ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, header := range headers {
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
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
