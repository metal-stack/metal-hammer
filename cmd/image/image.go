package image

import (
	"archive/tar"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	pb "github.com/cheggaaa/pb/v3"
	lz4 "github.com/pierrec/lz4/v4"
	"golang.org/x/sys/unix"

	//nolint:gosec
	"crypto/md5"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type Image struct {
	log *slog.Logger
}

func NewImage(log *slog.Logger) *Image {
	return &Image{log: log}
}

// Pull a image from s3
func (i *Image) Pull(image, destination string) error {
	i.log.Info("pull image", "image", image)
	md5destination := destination + ".md5"
	md5file := image + ".md5"
	err := i.download(image, destination)
	if err != nil {
		return fmt.Errorf("unable to pull image %s %w", image, err)
	}
	err = i.download(md5file, md5destination)
	defer os.Remove(md5destination)
	if err != nil {
		return fmt.Errorf("unable to pull md5 %s %w", md5file, err)
	}
	i.log.Info("check md5")
	matches, err := i.checkMD5(destination, md5destination)
	if err != nil || !matches {
		return fmt.Errorf("md5sum mismatch")
	}

	i.log.Info("pull image done", "image", image)
	return nil
}

// Burn a image pulling a tarball and unpack to a specific directory
func (i *Image) Burn(prefix, image, source string) error {
	i.log.Info("burn image", "image", image)
	begin := time.Now()

	file, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("%s: failed to open archive %w", source, err)

	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return fmt.Errorf("unable to stat %s %w", source, err)
	}

	if !strings.HasSuffix(image, "lz4") {
		return fmt.Errorf("unsupported image compression format of image:%s", image)
	}

	err = i.burn(file, stat.Size(), prefix)
	if err != nil {
		return fmt.Errorf("unable to burn image %s %w", source, err)
	}

	err = os.Remove(source)
	if err != nil {
		i.log.Warn("burn image unable to remove image source", "error", err)
	}

	i.log.Info("burn took", "duration", time.Since(begin))
	return nil
}

// burn decompresses the lz4 compressed tar stream r and extracts it to prefix.
// size is the compressed size of r, it is used for the progress bar only.
func (i *Image) burn(r io.Reader, size int64, prefix string) error {
	bar := pb.New64(size)
	bar.Set(pb.Bytes, true)
	bar.SetWidth(80)
	bar.Start()
	defer bar.Finish()

	return untar(i.log, lz4.NewReader(bar.NewProxyReader(r)), prefix)
}

// checkMD5 check the md5 signature of file with the md5sum given in the md5file.
// the content of the md5file must be in the form:
// <md5sum> filename
// this is the same format as create by the "md5sum" unix command
func (i *Image) checkMD5(file, md5file string) (bool, error) {
	md5fileContent, err := os.ReadFile(md5file)
	if err != nil {
		return false, fmt.Errorf("unable to read md5sum file %s %w", md5file, err)
	}
	expectedMD5, _, _ := strings.Cut(string(md5fileContent), " ")

	f, err := os.Open(file)
	if err != nil {
		return false, fmt.Errorf("unable to read file: %s %w", file, err)
	}
	defer f.Close()

	//nolint:gosec
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, fmt.Errorf("unable to calculate md5sum of file: %s %w", file, err)
	}
	sourceMD5 := fmt.Sprintf("%x", h.Sum(nil))
	i.log.Info("check md5", "source md5", sourceMD5, "expected md5", expectedMD5)
	if sourceMD5 != expectedMD5 {
		return false, fmt.Errorf("source md5:%s expected md5:%s", sourceMD5, expectedMD5)
	}
	return true, nil
}

// downloadFile will download from a source url to a local file dest.
// It's efficient because it will write as it downloads
// and not load the whole file into memory.
func (i *Image) download(source, dest string) error {
	i.log.Info("download", "from", source, "to", dest)
	out, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("unable to create destination %s %w", dest, err)
	}
	defer out.Close()

	// Get the data
	//nolint:gosec,noctx
	resp, err := http.Get(source)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("download of %s did not work, statuscode was: %d", source, resp.StatusCode)
	}

	fileSize := resp.ContentLength

	bar := pb.New64(fileSize)
	bar.Set(pb.Bytes, true)
	bar.SetWidth(80)
	bar.Start()
	defer bar.Finish()

	reader := bar.NewProxyReader(resp.Body)
	// Write the body to file
	_, err = io.Copy(out, reader)
	if err != nil {
		return err
	}

	return nil
}

type directoryModTime struct {
	path    string
	modTime time.Time
}

// untar reads a tar stream and extracts its contents into destination.
// It works on an io.Reader, so the archive does not need to be buffered
// or seekable and can be decompressed on the fly.
func untar(log *slog.Logger, r io.Reader, destination string) error {
	tr := tar.NewReader(r)
	var directories []directoryModTime
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeDir {
			destpath, err := extractPath(header.Name, destination)
			if err != nil {
				return err
			}
			restoreModTime, err := writeNewDir(log, destpath, header)
			if err != nil {
				return err
			}
			if restoreModTime {
				// Creating entries inside a directory updates its mtime, so
				// directory times can only be restored after the whole
				// archive has been extracted.
				directories = append(directories, directoryModTime{destpath, header.ModTime})
			}
			continue
		}
		if err := untarEntry(log, tr, header, destination); err != nil {
			return err
		}
	}
	for _, directory := range directories {
		if err := setModTime(directory.path, directory.modTime, false); err != nil {
			return err
		}
	}
	return nil
}

func untarEntry(log *slog.Logger, tr *tar.Reader, header *tar.Header, destination string) error {
	destpath, err := extractPath(header.Name, destination)
	if err != nil {
		return err
	}

	switch header.Typeflag {
	case tar.TypeReg, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return writeNewFile(log, destpath, tr, header)
	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(destpath), 0755); err != nil { //nolint:gosec
			return fmt.Errorf("%s: making directory for file: %w", destpath, err)
		}
		if err := os.Symlink(header.Linkname, destpath); err != nil {
			return fmt.Errorf("%s: making symbolic link for: %w", destpath, err)
		}
		if err := os.Lchown(destpath, header.Uid, header.Gid); err != nil {
			return fmt.Errorf("%s: changing symbolic link ownership: %w", destpath, err)
		}
		if err := setXattrs(log, destpath, header); err != nil {
			return err
		}
		return setModTime(destpath, header.ModTime, true)
	case tar.TypeLink:
		target, err := extractPath(header.Linkname, destination)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(destpath), 0755); err != nil { //nolint:gosec
			return fmt.Errorf("%s: making directory for file: %w", destpath, err)
		}
		if err := os.Link(target, destpath); err != nil {
			return fmt.Errorf("%s: making hard link for: %w", destpath, err)
		}
		// A hard link shares the inode with its target, which already carries
		// ownership, mode, xattrs and mtime. Do not chown it again: the kernel
		// clears setuid, setgid and security.capability on every chown.
		return nil
	case tar.TypeXGlobalHeader, tar.TypeXHeader:
		return nil
	default:
		return fmt.Errorf("%s: unknown type flag: %c", header.Name, header.Typeflag)
	}
}

// setXattrs applies the extended attributes stored in the archive header.
// POSIX ACLs are stored as system.posix_acl_access and system.posix_acl_default
// extended attributes, so they are covered as well.
//
// Filesystems like vfat do not support xattrs at all, and Linux refuses user.*
// xattrs on symlinks, so such failures are logged and skipped instead of
// aborting the installation.
func setXattrs(log *slog.Logger, path string, header *tar.Header) error {
	const prefix = "SCHILY.xattr."
	for key, value := range header.PAXRecords {
		name, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		err := unix.Lsetxattr(path, name, []byte(value), 0)
		switch {
		case err == nil:
		case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.EPERM):
			log.Warn("unable to set xattr, skipping", "path", path, "xattr", name, "error", err)
		default:
			return fmt.Errorf("%s: setting xattr %q: %w", path, name, err)
		}
	}
	return nil
}

// writeNewDir creates a directory and applies the metadata from the archive.
// Directories that are mount points, like /boot/efi, /proc, /sys, /dev or /tmp
// mounted before the image is burned, are left untouched: changing them would
// either fail (vfat refuses most chmods) or modify the metal-hammer system
// itself through the bind mounts. It returns whether the directory's mtime
// should be restored after extraction.
func writeNewDir(log *slog.Logger, path string, header *tar.Header) (bool, error) {
	if err := os.MkdirAll(path, 0755); err != nil { //nolint:gosec
		return false, fmt.Errorf("%s: making directory: %w", path, err)
	}
	mountPoint, err := isMountPoint(path)
	if err != nil {
		return false, err
	}
	if mountPoint {
		return false, nil
	}
	if err := os.Chown(path, header.Uid, header.Gid); err != nil {
		return false, fmt.Errorf("%s: changing directory ownership: %w", path, err)
	}
	// MkdirAll does not update the mode of an existing directory and applies
	// the process umask to newly created ones, so set the mode from the
	// archive explicitly. Do this after chown because chown may clear the
	// setuid and setgid bits.
	if err := os.Chmod(path, header.FileInfo().Mode()); err != nil {
		return false, fmt.Errorf("%s: changing directory mode: %w", path, err)
	}
	return true, setXattrs(log, path, header)
}

// isMountPoint reports whether path is the root of a mount. It uses
// STATX_ATTR_MOUNT_ROOT, which also detects bind mounts within the same
// filesystem, and falls back to comparing the device with the parent
// directory on kernels that do not report this attribute.
func isMountPoint(path string) (bool, error) {
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &stx); err != nil {
		return false, fmt.Errorf("%s: stat: %w", path, err)
	}
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 {
		return stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
	}
	var parent unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, filepath.Dir(path), unix.AT_SYMLINK_NOFOLLOW, 0, &parent); err != nil {
		return false, fmt.Errorf("%s: stat: %w", filepath.Dir(path), err)
	}
	return stx.Dev_major != parent.Dev_major || stx.Dev_minor != parent.Dev_minor, nil
}

func writeNewFile(log *slog.Logger, fpath string, in io.Reader, header *tar.Header) error {
	if err := os.MkdirAll(filepath.Dir(fpath), 0755); err != nil { //nolint:gosec
		return fmt.Errorf("%s: making directory for file: %w", fpath, err)
	}

	out, err := os.Create(fpath)
	if err != nil {
		return fmt.Errorf("%s: creating new file: %w", fpath, err)
	}
	defer out.Close()

	if err := out.Chown(header.Uid, header.Gid); err != nil {
		return fmt.Errorf("%s: changing file ownership: %w", fpath, err)
	}

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("%s: writing file: %w", fpath, err)
	}

	// Set the mode after writing because writing may clear the setuid and
	// setgid bits.
	if err := out.Chmod(header.FileInfo().Mode()); err != nil {
		return fmt.Errorf("%s: changing file mode: %w", fpath, err)
	}
	if err := setXattrs(log, fpath, header); err != nil {
		return err
	}
	return setModTime(fpath, header.ModTime, false)
}

// setModTime restores the modification time from the archive header without
// changing the access time. Symlinks and hardlinks to symlinks must be handled
// with AT_SYMLINK_NOFOLLOW so the target is not modified.
func setModTime(path string, modTime time.Time, noFollow bool) error {
	flags := 0
	if noFollow {
		flags = unix.AT_SYMLINK_NOFOLLOW
	}
	times := []unix.Timespec{
		{Nsec: unix.UTIME_OMIT},
		unix.NsecToTimespec(modTime.UnixNano()),
	}
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, path, times, flags); err != nil {
		return fmt.Errorf("%s: changing modification time: %w", path, err)
	}
	return nil
}

// extractPath joins name to destination and ensures the result stays inside
// destination, preventing path traversal (zip slip) attacks.
func extractPath(name, destination string) (string, error) {
	destpath := filepath.Join(destination, filepath.Clean(name))
	dest := filepath.Clean(destination)
	if destpath != dest && !strings.HasPrefix(destpath, dest+string(os.PathSeparator)) {
		return "", fmt.Errorf("%s: illegal file path", name)
	}
	return destpath, nil
}
