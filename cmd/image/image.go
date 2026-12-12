package image

import (
	"archive/tar"
	"fmt"
	"log/slog"
	"path/filepath"

	pb "github.com/cheggaaa/pb/v3"
	lz4 "github.com/pierrec/lz4/v4"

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

	lz4Reader := lz4.NewReader(file)
	i.log.Info("lz4", "size", lz4Reader.Size())
	creader := io.NopCloser(lz4Reader)
	// wild guess for lz4 compression ratio
	// lz4 is a stream format and therefore the
	// final size cannot be calculated upfront
	csize := stat.Size() * 2
	defer creader.Close()

	bar := pb.New64(csize)
	bar.Set(pb.Bytes, true)
	bar.Start()
	bar.SetWidth(80)

	reader := bar.NewProxyReader(creader)

	err = untar(reader, prefix)
	if err != nil {
		return fmt.Errorf("unable to burn image %s %w", source, err)
	}

	bar.Finish()

	err = os.Remove(source)
	if err != nil {
		i.log.Warn("burn image unable to remove image source", "error", err)
	}

	i.log.Info("burn took", "duration", time.Since(begin))
	return nil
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

// untar reads a tar stream and extracts its contents into destination.
// It works on an io.Reader, so the archive does not need to be buffered
// or seekable and can be decompressed on the fly.
func untar(r io.Reader, destination string) error {
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := untarEntry(tr, header, destination); err != nil {
			return err
		}
	}
	return nil
}

func untarEntry(tr *tar.Reader, header *tar.Header, destination string) error {
	destpath, err := extractPath(header.Name, destination)
	if err != nil {
		return err
	}

	switch header.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(destpath, 0755) //nolint:gosec
	case tar.TypeReg, tar.TypeRegA, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return writeNewFile(destpath, tr, header.FileInfo().Mode())
	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(destpath), 0755); err != nil { //nolint:gosec
			return fmt.Errorf("%s: making directory for file: %w", destpath, err)
		}
		if err := os.Symlink(header.Linkname, destpath); err != nil {
			return fmt.Errorf("%s: making symbolic link for: %w", destpath, err)
		}
		return nil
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
		return nil
	case tar.TypeXGlobalHeader, tar.TypeXHeader:
		return nil
	default:
		return fmt.Errorf("%s: unknown type flag: %c", header.Name, header.Typeflag)
	}
}

func writeNewFile(fpath string, in io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(fpath), 0755); err != nil { //nolint:gosec
		return fmt.Errorf("%s: making directory for file: %w", fpath, err)
	}

	out, err := os.Create(fpath)
	if err != nil {
		return fmt.Errorf("%s: creating new file: %w", fpath, err)
	}
	defer out.Close()

	if err := out.Chmod(mode); err != nil {
		return fmt.Errorf("%s: changing file mode: %w", fpath, err)
	}

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("%s: writing file: %w", fpath, err)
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
