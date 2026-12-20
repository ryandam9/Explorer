package s3tui

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/ulikunitz/xz/lzma"
)

const pdfDefaultCap = 32 << 20

type previewLimits struct{ archive, member, pdf int64 }

func (m *Model) limits() previewLimits {
	limits := previewLimits{tarCompressedCap, memberPreviewCap, pdfDefaultCap}
	if m.cfg != nil {
		a := m.cfg.App
		limits.archive = previewLimit(a.ArchiveMaxSize, limits.archive)
		limits.member = previewLimit(a.MemberMaxSize, limits.member)
		limits.pdf = previewLimit(a.PDFMaxSize, limits.pdf)
	}
	return limits
}

func previewLimit(s string, fallback int64) int64 {
	n, ok := parseByteSize(s)
	if !ok || n <= 0 {
		return fallback
	}
	return max(minTextPreviewCap, min(n, maxTextPreviewCap))
}

func zipMethod(method uint16) string {
	switch method {
	case zip.Store:
		return "Stored"
	case zip.Deflate:
		return "Deflate"
	case 12:
		return "BZIP2"
	case 14:
		return "LZMA"
	default:
		return fmt.Sprintf("Method %d", method)
	}
}

// Register per reader so archive/zip still checks sizes and checksums.
func registerCodecs(z *zip.Reader, f *zip.File) error {
	if f.Flags&1 != 0 || f.Method == 99 {
		return errors.New("encrypted ZIP entry · download the archive and open it in a compatible reader")
	}
	switch f.Method {
	case zip.Store, zip.Deflate:
	case 12:
		z.RegisterDecompressor(12, func(r io.Reader) io.ReadCloser { return io.NopCloser(bzip2.NewReader(r)) })
	case 14:
		z.RegisterDecompressor(14, func(r io.Reader) io.ReadCloser {
			dec, err := zipLZMA(r, f)
			if err != nil {
				return failedDecoder{err}
			}
			return io.NopCloser(dec)
		})
	default:
		return fmt.Errorf("unsupported ZIP compression method %d · download the archive to open it locally", f.Method)
	}
	return nil
}

type failedDecoder struct{ err error }

func (d failedDecoder) Read([]byte) (int, error) { return 0, d.err }
func (d failedDecoder) Close() error             { return nil }

// ZIP method 14 stores two version bytes, a properties length and five
// property bytes. Reconstruct the classic LZMA header without copying the body.
func zipLZMA(r io.Reader, f *zip.File) (io.Reader, error) {
	var prefix [9]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint16(prefix[2:4]) != 5 {
		return nil, errors.New("invalid ZIP LZMA properties")
	}
	var header [13]byte
	copy(header[:5], prefix[4:])
	size := f.UncompressedSize64
	if f.Flags&2 != 0 {
		size = ^uint64(0)
	}
	binary.LittleEndian.PutUint64(header[5:], size)
	return (lzma.ReaderConfig{DictCap: 32 << 20}).NewReader(io.MultiReader(bytes.NewReader(header[:]), r))
}

func (file archiveMember) read(key string, data []byte, limit int64) ([]byte, bool, bool, error) {
	if file.Occurrence == 0 {
		return archiveMemberContent(key, data, file.Name, limit)
	}
	if !looksLikeZip(key) {
		b, tr, err := tarOccurrence(data, file.Name, file.Occurrence, limit)
		return b, tr, false, err
	}
	return zipOccurrence(data, file.Name, file.Occurrence, limit)
}
