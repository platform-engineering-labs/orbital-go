// Package archive reads and writes the .opkg archive: a package's manifest
// and the contents of its files, in one file.
//
//	preamble   16 bytes
//	manifest   the manifest as JSON, compressed
//	payload    the contents of each file, each compressed on its own
//
// An archive has one form for a given manifest and payload, and nothing in it
// is unaccounted for: [Open] refuses a file with bytes that belong to no part
// of it.
//
// A [Builder] collects what a package contains, from a directory or from
// actions given one by one, and writes its archive.
//
// The rules are in Design.md in the Rust repository, under Archives and
// Building, and both implementations pass the same test vectors.
package archive

import (
	"bytes"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/klauspost/compress/zstd"
	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Magic is what an archive starts with.
const Magic = "OPKG"

// MaxManifest is the most bytes a manifest may have as JSON: 64 MiB.
const MaxManifest = 64 << 20

// DefaultLevel is the compression level archives are written with unless
// another is asked for. A package is built once and fetched many times.
const DefaultLevel = 19

// MaxLevel is the highest compression level an archive is written with. The
// levels above it want a window larger than a reader allows.
const MaxLevel = 19

const (
	// compressionZstd is the compression of the manifest and the payload:
	// Zstandard.
	compressionZstd = 1
	// preambleSize is how long the preamble is.
	preambleSize = 16
	// maxWindow is the largest window a reader gives the decompressor: 2^23
	// bytes, 8 MiB. Data that needs more is refused, so an archive cannot
	// make its reader hold more than that for a file it reads. A writer stays
	// within it at every level.
	maxWindow = 1 << 23
)

// FileName returns the name of a package's archive:
// formae@1.2.3_20261221T093000Z-darwin-arm64.opkg.
func FileName(header *orbital.Header) string {
	return orbital.ArchiveName(header.Name, header.Version, header.Platform())
}

func fail(code orbital.Code, format string, args ...any) error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return fail(orbital.CodeInvalidArchive, "invalid archive: "+format, args...)
}

// ioError says that a read or a write failed.
func ioError(err error) error {
	if err == nil {
		return nil
	}
	var known *orbital.Error
	if errors.As(err, &known) {
		return err
	}
	return &orbital.Error{Code: orbital.CodeIO, Message: err.Error(), Err: err}
}

// Archive is an archive that has been opened: its manifest read and its
// layout checked.
//
// Opening verifies no signature and reads no file's contents. The manifest
// says who signed it ([orbital.Manifest.Verify]); [Archive.CheckContents]
// says whether the payload is what the manifest describes.
type Archive struct {
	reader   io.ReaderAt
	manifest *orbital.Manifest
	// payload is where the payload starts in the file, and length how long
	// the file is.
	payload, length int64
}

// Open reads the preamble and the manifest of the archive in the size bytes
// of r, and checks that the payload is laid out as the manifest says.
//
// It fails with [orbital.CodeInvalidArchive] when the file is not an archive
// or breaks the format's rules, with [orbital.CodeUnsupportedVersion] and
// [orbital.CodeUnsupportedCompression] when it is one this implementation
// cannot read, and with whatever the manifest breaks of its own rules.
func Open(r io.ReaderAt, size int64) (*Archive, error) {
	if size < preambleSize {
		return nil, invalid("the file is shorter than the 16-byte preamble")
	}
	var preamble [preambleSize]byte
	if _, err := r.ReadAt(preamble[:], 0); err != nil {
		return nil, ioError(err)
	}
	if string(preamble[:4]) != Magic {
		return nil, invalid("the file does not start with OPKG")
	}
	// the version decides how everything after it is read
	if preamble[4] != orbital.FormatVersion {
		return nil, fail(orbital.CodeUnsupportedVersion,
			"unsupported format version %d: this implementation reads version %d",
			preamble[4], orbital.FormatVersion)
	}
	if preamble[5] != compressionZstd {
		return nil, fail(orbital.CodeUnsupportedCompression,
			"unsupported compression %d: this implementation reads Zstandard, which is 1", preamble[5])
	}
	if preamble[6] != 0 || preamble[7] != 0 {
		return nil, invalid("the reserved bytes must be zero")
	}
	stored := int64(binary.LittleEndian.Uint32(preamble[8:12]))
	jsonSize := binary.LittleEndian.Uint32(preamble[12:16])
	if jsonSize > MaxManifest {
		return nil, invalid("the manifest is larger than 64 MiB")
	}
	if stored > size-preambleSize {
		return nil, invalid("the manifest extends past the end of the file")
	}

	var json bytes.Buffer
	packed := io.NewSectionReader(r, preambleSize, stored)
	decoder, err := newDecoder()
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	if _, err := unpack(decoder, packed, uint64(jsonSize), &json); err != nil {
		var stopped *unpackError
		if !errors.As(err, &stopped) {
			return nil, err
		}
		switch stopped.kind {
		case damaged:
			return nil, invalid("failed to decompress the manifest: %v", stopped.err)
		case tooLong, tooShort:
			return nil, invalid("the manifest size does not match the size recorded in the archive")
		default:
			return nil, ioError(stopped.err)
		}
	}
	manifest, err := orbital.ParseManifest(json.Bytes())
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(manifest.JSON(), json.Bytes()) {
		return nil, invalid("the manifest is not in canonical form")
	}

	// The payload is the files' contents in the order of the manifest, with
	// nothing before, between or after them.
	payload := preambleSize + stored
	room := uint64(size - payload)
	var next uint64
	for _, file := range files(manifest) {
		if file.Offset != next {
			return nil, invalid("the contents of %s start at offset %d in the payload, expected offset %d",
				file.Path, file.Offset, next)
		}
		if (file.Size == 0) != (file.Csize == 0) {
			return nil, invalid("%s is %d bytes but takes %d bytes in the payload: an empty file must take none and any other file must take some",
				file.Path, file.Size, file.Csize)
		}
		if file.Csize > room-next {
			return nil, invalid("the payload is %d bytes but the manifest accounts for more", room)
		}
		next += file.Csize
	}
	if next != room {
		return nil, invalid("the payload is %d bytes but the manifest accounts for %d", room, next)
	}
	return &Archive{reader: r, manifest: manifest, payload: payload, length: size}, nil
}

// Manifest returns the package's manifest. It is the archive's own: do not
// change it.
func (a *Archive) Manifest() *orbital.Manifest { return a.manifest }

// ReadFile writes the contents of the file at path to out.
//
// The contents are checked as they are written. A failure can therefore come
// after part of them has been written, and what was written is then not to be
// used.
//
// It fails with [orbital.CodeNoSuchFile] when the package has no file at
// path: nothing at all, or a directory or a symlink. It fails with
// [orbital.CodeContentsMismatch] when the payload does not hold what the
// manifest says the file is.
func (a *Archive) ReadFile(path orbital.TreePath, out io.Writer) error {
	action, _ := a.manifest.At(path)
	file, ok := action.(*orbital.File)
	if !ok {
		return fail(orbital.CodeNoSuchFile, "the package has no file %s", path)
	}
	decoder, err := newDecoder()
	if err != nil {
		return err
	}
	defer decoder.Close()
	return a.readFile(decoder, file, out)
}

// readFile reads a file of this archive's manifest, with a decoder that is
// the caller's to close, so that the files of a package are read with one.
func (a *Archive) readFile(decoder *zstd.Decoder, file *orbital.File, out io.Writer) error {
	wrong := func(why string) error {
		return fail(orbital.CodeContentsMismatch, "contents mismatch for %s: %s", file.Path, why)
	}
	digest := opki.DigestOf(nil)
	if file.Size != 0 {
		// the file is one of this archive's, whose layout Open checked
		packed := io.NewSectionReader(a.reader, a.payload+int64(file.Offset), int64(file.Csize))
		var err error
		if digest, err = unpack(decoder, packed, file.Size, out); err != nil {
			var stopped *unpackError
			if !errors.As(err, &stopped) {
				return err
			}
			switch stopped.kind {
			case damaged:
				return wrong("the data cannot be decompressed")
			case tooLong:
				return wrong("the data is longer than the size in the manifest")
			case tooShort:
				return wrong("the data is shorter than the size in the manifest")
			default:
				return ioError(stopped.err)
			}
		}
	}
	if digest != file.Digest {
		return wrong("the digest does not match the manifest")
	}
	return nil
}

// CheckContents checks that the payload holds every file the manifest
// describes: each decompresses to the size and the digest given.
func (a *Archive) CheckContents() error {
	decoder, err := newDecoder()
	if err != nil {
		return err
	}
	defer decoder.Close()
	for _, file := range files(a.manifest) {
		if err := a.readFile(decoder, file, io.Discard); err != nil {
			return err
		}
	}
	return nil
}

// WriteWith writes the archive again with manifest in place of its own, which
// may differ only in its signatures. The payload is copied as it is.
//
// It fails with [orbital.CodeInvalidManifest] when manifest differs in more
// than its signatures.
func (a *Archive) WriteWith(manifest *orbital.Manifest, out io.Writer) error {
	if !bytes.Equal(manifest.SigningJSON(), a.manifest.SigningJSON()) {
		return fail(orbital.CodeInvalidManifest,
			"invalid manifest: the new manifest differs from the archive's manifest in more than its signatures")
	}
	payload := io.NewSectionReader(a.reader, a.payload, a.length-a.payload)
	return write(out, manifest, payload, DefaultLevel)
}

// Sign signs the package with key, dated at, and writes the signed archive to
// out. It returns the manifest written.
//
// The signature is added to the ones the package has, replacing an earlier
// one by the same key.
func (a *Archive) Sign(key *opki.PrivateKey, at time.Time, out io.Writer) (*orbital.Manifest, error) {
	// a copy, so that a failure leaves the archive's manifest as it was
	manifest, err := orbital.ParseManifest(a.manifest.JSON())
	if err != nil {
		return nil, err
	}
	if err := manifest.Sign(key, at); err != nil {
		return nil, err
	}
	if err := a.WriteWith(manifest, out); err != nil {
		return nil, err
	}
	return manifest, nil
}

// files returns the manifest's files, in the order their contents are in the
// payload.
func files(manifest *orbital.Manifest) []*orbital.File {
	var out []*orbital.File
	for _, action := range manifest.Contents() {
		if file, ok := action.(*orbital.File); ok {
			out = append(out, file)
		}
	}
	return out
}

// write writes an archive: the preamble, manifest, and then payload, which
// already holds the compressed contents the manifest describes.
func write(out io.Writer, manifest *orbital.Manifest, payload io.Reader, level int) error {
	json := manifest.JSON()
	if len(json) > MaxManifest {
		return invalid("the manifest is larger than 64 MiB")
	}
	encoder, err := zstd.NewWriter(nil, encoderOptions(level)...)
	if err != nil {
		return ioError(err)
	}
	packed := encoder.EncodeAll(json, nil)
	_ = encoder.Close()
	if uint64(len(packed)) > 1<<32-1 {
		return invalid("the manifest is larger than 64 MiB")
	}

	var preamble [preambleSize]byte
	copy(preamble[:4], Magic)
	preamble[4] = orbital.FormatVersion
	preamble[5] = compressionZstd
	binary.LittleEndian.PutUint32(preamble[8:12], uint32(len(packed)))
	binary.LittleEndian.PutUint32(preamble[12:16], uint32(len(json)))
	if _, err := out.Write(preamble[:]); err != nil {
		return ioError(err)
	}
	if _, err := out.Write(packed); err != nil {
		return ioError(err)
	}
	if _, err := io.Copy(out, payload); err != nil {
		return ioError(err)
	}
	return nil
}

func encoderOptions(level int) []zstd.EOption {
	return []zstd.EOption{
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(min(max(level, 1), MaxLevel))),
		// the window is 8 MiB at most at every level, which is all a reader
		// allows
		zstd.WithEncoderConcurrency(1),
	}
}

// unpackKind is why compressed data did not come to what was expected.
type unpackKind int

const (
	// damaged: it is not Zstandard data, is cut short, or needs too large a
	// window.
	damaged unpackKind = iota
	// tooLong: it decompresses to more bytes than expected.
	tooLong
	// tooShort: it decompresses to fewer.
	tooShort
	// unwritten: the contents could not be written where they were to go.
	unwritten
)

type unpackError struct {
	kind unpackKind
	err  error
}

func (e *unpackError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return "the data is not the size expected"
}

// newDecoder returns what decompresses the manifest and the files, with the
// window it may use. Whoever makes one closes it.
//
// It works on the goroutine that reads from it and starts none of its own:
// what is read one file at a time gains nothing from more, and a decoder that
// is left unclosed then holds nothing.
func newDecoder() (*zstd.Decoder, error) {
	decoder, err := zstd.NewReader(nil,
		zstd.WithDecoderMaxWindow(maxWindow),
		zstd.WithDecoderConcurrency(1),
	)
	return decoder, ioError(err)
}

// unpack decompresses all of packed into out with decoder, which is left
// ready for the next. It must come to exactly size bytes. It returns their
// digest.
func unpack(decoder *zstd.Decoder, packed io.Reader, size uint64, out io.Writer) (opki.Digest, error) {
	// whatever the last use left unread is dropped
	if err := decoder.Reset(packed); err != nil {
		return opki.Digest{}, &unpackError{damaged, err}
	}

	hash := sha512.New()
	left := size
	buffer := make([]byte, 64<<10)
	for {
		count, err := decoder.Read(buffer)
		if count > 0 {
			if uint64(count) > left {
				return opki.Digest{}, &unpackError{kind: tooLong}
			}
			left -= uint64(count)
			hash.Write(buffer[:count])
			if _, err := out.Write(buffer[:count]); err != nil {
				return opki.Digest{}, &unpackError{unwritten, err}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return opki.Digest{}, &unpackError{damaged, err}
		}
	}
	if left > 0 {
		return opki.Digest{}, &unpackError{kind: tooShort}
	}
	return opki.Digest(hash.Sum(nil)), nil
}
