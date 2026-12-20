package s3tui

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// Size caps for fetching and decompressing compressed objects. Previews are
// bounded so a multi-gigabyte log archive can't exhaust memory; the UI shows a
// "truncated" note when a cap is hit.
const (
	textPreviewCap     = 10 << 20 // default bytes fetched for a text/XML/JSON preview
	gzCompressedCap    = 4 << 20  // bytes fetched for a plain .gz preview
	gzDecompressedCap  = 4 << 20  // decompressed bytes shown for a plain .gz
	tarCompressedCap   = 32 << 20 // bytes fetched for a .tar(.gz) archive
	tarDecompressedCap = 96 << 20
	memberPreviewCap   = 4 << 20 // decompressed bytes shown for one archive member
)

// Bounds for a user-configured text preview cap: a tiny window is useless and
// an unbounded one defeats the point of a bounded preview (CLAUDE.md §14/§5).
const (
	minTextPreviewCap = 4 << 10  // 4 KB floor
	maxTextPreviewCap = 64 << 20 // 64 MB ceiling
)

// parsePreviewCap turns a human-readable size ("10MB", "512KB", "1048576") into
// a byte count for the text preview window. An empty/blank or unparseable value
// falls back to the built-in default; the result is clamped to [min,max] so the
// preview stays bounded no matter what the config says.
func parsePreviewCap(s string) int64 {
	n, ok := parseByteSize(s)
	if !ok {
		return textPreviewCap
	}
	if n < minTextPreviewCap {
		return minTextPreviewCap
	}
	if n > maxTextPreviewCap {
		return maxTextPreviewCap
	}
	return n
}

// parseByteSize parses a size like "10MB", "512 KB", "1.5mb", or a bare byte
// count ("1048576"). It accepts B/KB/MB/GB (decimal, 1 KB = 1024 B to match how
// object sizes are shown elsewhere). ok is false for empty or malformed input.
func parseByteSize(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	upper := strings.ToUpper(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(upper, "GB"):
		mult, upper = 1<<30, strings.TrimSpace(strings.TrimSuffix(upper, "GB"))
	case strings.HasSuffix(upper, "MB"):
		mult, upper = 1<<20, strings.TrimSpace(strings.TrimSuffix(upper, "MB"))
	case strings.HasSuffix(upper, "KB"):
		mult, upper = 1<<10, strings.TrimSpace(strings.TrimSuffix(upper, "KB"))
	case strings.HasSuffix(upper, "B"):
		upper = strings.TrimSpace(strings.TrimSuffix(upper, "B"))
	}
	if upper == "" {
		return 0, false
	}
	// Allow a fractional value with a unit, e.g. "1.5MB".
	if f, err := strconv.ParseFloat(upper, 64); err == nil {
		if f <= 0 {
			return 0, false
		}
		return int64(f * float64(mult)), true
	}
	return 0, false
}

// looksLikeGzip reports whether key is a plain gzip stream (a single compressed
// file), as opposed to a gzipped tar archive.
func looksLikeGzip(key string) bool {
	lower := strings.ToLower(key)
	if !strings.HasSuffix(lower, ".gz") {
		return false
	}
	return !isTarArchive(lower)
}

// errZipTooLarge explains why a big zip cannot be browsed. The cap could be
// lifted by fetching the last few kilobytes to locate the central directory
// and then ranged-reading only the members opened, which is how a zip is meant
// to be read remotely; until then, say plainly what the limit is.
var errZipTooLarge = fmt.Errorf("zip is larger than the %d MB preview window — download it to open the files inside",
	tarCompressedCap>>20)

// looksLikeZip reports whether key is a zip archive.
func looksLikeZip(key string) bool {
	return strings.HasSuffix(strings.ToLower(key), ".zip")
}

// looksLikeTar reports whether key is a tar archive, optionally gzip-compressed.
func looksLikeTar(key string) bool {
	return isTarArchive(strings.ToLower(key))
}

func isTarArchive(lower string) bool {
	return strings.HasSuffix(lower, ".tar") ||
		strings.HasSuffix(lower, ".tar.gz") ||
		strings.HasSuffix(lower, ".tgz")
}

// innerName returns the logical filename inside a single-file compressor: it
// strips a trailing .gz so the content can be routed by its real extension
// (e.g. access.csv.gz → access.csv → CSV table).
func innerName(key string) string {
	base := path.Base(key)
	if strings.HasSuffix(strings.ToLower(base), ".gz") {
		return base[:len(base)-len(".gz")]
	}
	return base
}

// isGzipCompressed reports whether key (or a tar archive) is gzip-wrapped.
func isGzipCompressed(key string) bool {
	lower := strings.ToLower(key)
	return strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".tgz")
}

// gunzip decompresses up to maxOut bytes of a gzip stream. A truncated input
// (the preview only fetched the first chunk) is tolerated: the bytes decoded so
// far are returned with truncated=true rather than an error.
func gunzip(data []byte, maxOut int64) (out []byte, truncated bool, err error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, false, err
	}
	defer zr.Close()
	zr.Multistream(true)

	buf, truncated, err := readCapped(zr, maxOut)
	if err != nil && !isTruncationError(err) {
		return buf, truncated, err
	}
	return buf, truncated, nil
}

// readCapped reads up to maxOut bytes from r. It returns truncated=true when r
// still had data at the cap.
func readCapped(r io.Reader, maxOut int64) (data []byte, truncated bool, err error) {
	limited := io.LimitReader(r, maxOut)
	data, err = io.ReadAll(limited)
	if err != nil {
		return data, false, err
	}
	if int64(len(data)) == maxOut {
		// Peek one more byte to see whether more content exists.
		var one [1]byte
		if n, peekErr := r.Read(one[:]); peekErr != nil && peekErr != io.EOF {
			return data, false, peekErr
		} else if n > 0 {
			truncated = true
		}
	}
	return data, truncated, nil
}

// isTruncationError reports whether err is the expected end-of-stream condition
// for a deliberately truncated compressed input.
func isTruncationError(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// isTruncationErrorTar treats a short read of a deliberately truncated archive
// as a normal stop, not a failure.
func isTruncationErrorTar(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// archiveMember is one entry in a tar archive listing.
type archiveMember struct {
	Occurrence int
	Packed     uint64
	Method     string
	Encrypted  bool
	Name       string
	Size       int64
	Dir        bool
}

// tarMembers lists the regular files in a tar archive (raw tar bytes, already
// gunzipped if needed). Directories and special entries are skipped. A
// truncated archive yields the members read before the cut-off.
func tarMembers(data []byte) ([]archiveMember, error) {
	tr := tar.NewReader(bytes.NewReader(data))
	var members []archiveMember
	seen := map[string]int{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if isTruncationErrorTar(err) {
				break // keep what we listed before the truncated tail
			}
			return members, err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			members = append(members, archiveMember{Name: hdr.Name, Dir: true})
		case tar.TypeReg, tar.TypeRegA:
			members = append(members, archiveMember{Name: hdr.Name, Size: hdr.Size, Occurrence: seen[hdr.Name]})
			seen[hdr.Name]++
		}
	}
	return members, nil
}

// zipMembers lists the entries in a zip archive.
//
// Unlike tar, a zip cannot be read from a prefix of the file: the central
// directory that names its entries lives at the *end*. A truncated download is
// therefore not a partial archive but an unreadable one, and the caller is
// expected to have checked for truncation before calling this — see
// errZipTruncated for the message the UI shows instead.
func zipMembers(data []byte) ([]archiveMember, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	members := make([]archiveMember, 0, len(zr.File))
	seen := map[string]int{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			members = append(members, archiveMember{Name: f.Name, Dir: true})
			continue
		}
		members = append(members, archiveMember{
			Name: f.Name, Occurrence: seen[f.Name], Packed: f.CompressedSize64, Method: zipMethod(f.Method), Encrypted: f.Flags&1 != 0 || f.Method == 99,
			//nolint:gosec // UncompressedSize64 is a size for display, bounded on read
			Size: int64(min(f.UncompressedSize64, 1<<63-1)),
		})
		seen[f.Name]++
	}
	return members, nil
}

// zipMemberContent extracts one member's content (up to maxOut bytes) from raw
// zip bytes. An entry stored with a compression method Go does not implement —
// or an encrypted one — fails here rather than silently showing nothing.
//
// repaired reports that the archive's central directory did not lead to the
// member and it had to be located by scanning (see ziprepair.go), so the UI
// can say the archive is malformed rather than present recovered content as
// ordinary content.
func zipMemberContent(data []byte, name string, maxOut int64) (out []byte, truncated, repaired bool, err error) {
	return zipOccurrence(data, name, 0, maxOut)
}
func zipOccurrence(data []byte, name string, occurrence int, maxOut int64) (out []byte, truncated, repaired bool, err error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, false, false, err
	}
	for _, f := range zr.File {
		if f.Name != name || f.FileInfo().IsDir() {
			continue
		}
		if occurrence > 0 {
			occurrence--
			continue
		}
		if err := registerCodecs(zr, f); err != nil {
			return nil, false, false, err
		}
		return zipOpenMember(data, f, maxOut)
	}
	return nil, false, false, errors.New("member not found in archive")
}

// tarMemberContent extracts one member's content (up to maxOut bytes) from raw
// tar bytes.
func tarMemberContent(data []byte, name string, maxOut int64) (out []byte, truncated bool, err error) {
	return tarOccurrence(data, name, 0, maxOut)
}
func tarOccurrence(data []byte, name string, occurrence int, maxOut int64) (out []byte, truncated bool, err error) {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, false, errors.New("member not found in archive")
		}
		if err != nil {
			if isTruncationErrorTar(err) {
				return nil, false, errors.New("member not found before the archive was truncated")
			}
			return nil, false, err
		}
		if hdr.Name == name && (hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA) {
			if occurrence > 0 {
				occurrence--
				continue
			}
			return readCapped(tr, maxOut)
		}
	}
}
