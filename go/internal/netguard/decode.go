package netguard

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxEncodings is libcurl's limit on the codings of one response.
const maxEncodings = 5

// encodings are the content codings of a response, in the order applied.
func encodings(h http.Header) ([]string, error) {
	var out []string
	for _, value := range h.Values("Content-Encoding") {
		for name := range strings.SplitSeq(value, ",") {
			if name = strings.TrimSpace(name); name != "" {
				out = append(out, asciiLower(name))
			}
		}
	}
	if len(out) > maxEncodings {
		return nil, fmt.Errorf("%w: more than %d content codings", ErrEncoding, maxEncodings)
	}
	return out, nil
}

// readBody reads a whole response body and decodes it, as libcurl does. It
// fails when the body is cut short on the wire or wrongly coded, or decodes to
// more than limit bytes. A compressed stream that stops early inside a whole
// body keeps what it held, as production's libcurl does (8.24 refuses it).
func readBody(ctx context.Context, body io.Reader, codings []string, limit int64) ([]byte, error) {
	src := &wireReader{r: body}
	// Each layer checks ctx: a few nested bytes can keep a decoder busy far
	// past the hop's timeout without another byte from the server.
	wire := bufio.NewReader(ctxReader{ctx, src})
	if _, err := wire.Peek(1); err == io.EOF {
		return []byte{}, nil
	} else if err != nil {
		return nil, err
	}
	// cut is a decoder that ran out of a body that did arrive whole.
	cut := func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) && src.err == nil }

	// The reader of each layer is a ByteReader, so a decoder takes no byte
	// past its own end and what is left over can be seen.
	r := wire
	var whole []*bufio.Reader
	for i := len(codings) - 1; i >= 0; i-- {
		var decoded io.Reader
		var err error
		switch codings[i] {
		case "identity", "none":
			continue
		case "gzip", "x-gzip":
			// curl lets zlib tell the two headers apart. A wrong one is
			// refused on sight, however short the body.
			switch h, _ := r.Peek(2); {
			case len(h) == 2 && h[0] == 0x1f && h[1] == 0x8b:
				var z *gzip.Reader
				if z, err = gzip.NewReader(r); err == nil {
					z.Multistream(false)
					decoded = z
				}
			case isZlib(r):
				decoded, err = zlib.NewReader(r)
			default:
				err = gzip.ErrHeader
			}
			if err == nil {
				whole = append(whole, r)
			}
		case "deflate":
			if isZlib(r) {
				decoded, err = zlib.NewReader(r)
				whole = append(whole, r)
			} else {
				// Servers also send raw deflate; bytes after it are ignored.
				decoded = flate.NewReader(r)
			}
		default:
			return nil, fmt.Errorf("%w: %q", ErrEncoding, codings[i])
		}
		if cut(err) {
			// Not even the header arrived: the layer holds nothing.
			decoded = strings.NewReader("")
		} else if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrEncoding, err)
		}
		r = bufio.NewReader(ctxReader{ctx, decoded})
	}

	out, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil && !cut(err) {
		return nil, err
	}
	if int64(len(out)) > limit {
		return nil, ErrTooLarge
	}
	for _, layer := range whole {
		if _, err := layer.Peek(1); err != io.EOF && !cut(err) {
			return nil, fmt.Errorf("%w: data after the end of the compressed stream", ErrEncoding)
		}
	}
	// A raw deflate stream can end before the body does.
	if _, err := io.Copy(io.Discard, wire); err != nil {
		return nil, err
	}
	return out, nil
}

// wireReader remembers how the body failed, if it did: a decoder may report
// that as its own stream stopping early.
type wireReader struct {
	r   io.Reader
	err error
}

func (w *wireReader) Read(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.r.Read(p)
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// isZlib reports whether r starts with a zlib header, or with too little to
// tell.
func isZlib(r *bufio.Reader) bool {
	h, err := r.Peek(2)
	if err != nil {
		return true
	}
	return h[0]&0x0f == 8 && h[0]>>4 <= 7 && (uint(h[0])<<8|uint(h[1]))%31 == 0
}
