package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const chunk = 4 << 20

// errVerify reports a copy that reads back different from what was written.
var errVerify = errors.New("核对不一致，拷贝后的文件与卡上的不同")

// copyVerified copies src to dst, reads the copy back from disk and compares
// it with what came off the card. dst only appears once that succeeded. tick
// is called with the bytes handled: size bytes for copying and size bytes
// for checking. It returns the SHA-256 of the contents.
func copyVerified(ctx context.Context, src file, dst string, tick func(n int64, checking bool)) (string, error) {
	partial := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".partial")
	defer os.Remove(partial)

	var written, checked int64
	count := func(n int64, checking bool) {
		if checking {
			checked += n
		} else {
			written += n
		}
		tick(n, checking)
	}
	var err error
	// One bad write is worth a second try; a second one is reported.
	for range 2 {
		if written > 0 {
			tick(-written, false)
			tick(-checked, true)
			written, checked = 0, 0
		}
		var want, got string
		if want, err = writeCopy(ctx, src, partial, count); err != nil {
			return "", err
		}
		if got, err = hashFile(ctx, partial, func(n int64) { count(n, true) }); err != nil {
			return "", err
		}
		if want == got {
			return want, os.Rename(partial, dst)
		}
		err = errVerify
	}
	return "", err
}

func writeCopy(ctx context.Context, src file, partial string, count func(int64, bool)) (string, error) {
	in, err := os.Open(src.path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	noCache(in)
	out, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer out.Close()
	noCache(out)

	h := sha256.New()
	n, err := pump(ctx, in, func(b []byte) error {
		h.Write(b)
		if _, err := out.Write(b); err != nil {
			return err
		}
		count(int64(len(b)), false)
		return nil
	})
	if err != nil {
		return "", err
	}
	if n != src.size {
		return "", fmt.Errorf("只读到 %d 字节，应为 %d 字节", n, src.size)
	}
	// Some network volumes cannot flush; reading back still checks them.
	if err := out.Sync(); err != nil && !errors.Is(err, syscall.ENOTSUP) {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if err := os.Chtimes(partial, src.modTime, src.modTime); err != nil {
		return "", err
	}
	return sum(h), nil
}

func hashFile(ctx context.Context, path string, tick func(int64)) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	noCache(f)
	h := sha256.New()
	_, err = pump(ctx, f, func(b []byte) error {
		h.Write(b)
		tick(int64(len(b)))
		return nil
	})
	return sum(h), err
}

// sameContent compares two files byte by byte, returning the SHA-256 of their
// contents when they are the same.
func sameContent(ctx context.Context, a, b string, tick func(int64)) (string, bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return "", false, err
	}
	defer fa.Close()
	noCache(fa)
	fb, err := os.Open(b)
	if err != nil {
		return "", false, err
	}
	defer fb.Close()
	noCache(fb)

	h := sha256.New()
	other := make([]byte, chunk)
	errDiffer := errors.New("differ")
	_, err = pump(ctx, fa, func(x []byte) error {
		y := other[:len(x)]
		if _, err := io.ReadFull(fb, y); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return errDiffer
			}
			return err
		}
		if !bytes.Equal(x, y) {
			return errDiffer
		}
		h.Write(x)
		tick(int64(len(x)))
		return nil
	})
	if errors.Is(err, errDiffer) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if n, _ := fb.Read(other[:1]); n > 0 {
		return "", false, nil
	}
	return sum(h), true, nil
}

// pump reads r to its end, handing each piece to use, until ctx is done.
func pump(ctx context.Context, r io.Reader, use func([]byte) error) (int64, error) {
	buf := make([]byte, chunk)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			total += int64(n)
			if err := use(buf[:n]); err != nil {
				return total, err
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

func sum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }
