package transcoder

import (
	"github.com/barnacs/compy/proxy"
	"github.com/chai2010/webp"
	"image/gif"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"net/http"
)

type Gif struct{ Mode string }

func (t *Gif) Transcode(w *proxy.ResponseWriter, r *proxy.ResponseReader, headers http.Header) error {
	if t.Mode == "animated" {
		return t.animated(w, r, headers)
	}
	img, err := gif.Decode(r)
	if err != nil {
		return err
	}
	if SupportsWebP(headers) {
		w.Header().Set("Content-Type", "image/webp")
		options := webp.Options{
			Lossless: true,
		}
		if err = webp.Encode(w, img, &options); err != nil {
			return err
		}
	} else {
		if err = gif.Encode(w, img, nil); err != nil {
			return err
		}
	}
	return nil
}

const maxGIFBytes = 8 << 20
const maxGIFPixels = 4 << 20
var gifSlots = make(chan struct{}, 2)

// animated preserves the original response whenever conversion is unsupported,
// busy, too expensive, fails, or does not save bytes.
func (t *Gif) animated(w *proxy.ResponseWriter, r *proxy.ResponseReader, headers http.Header) error {
	if !SupportsWebP(headers) || r.Header().Get("Content-Encoding") != "" {
		return w.ReadFrom(r)
	}
	select {
	case gifSlots <- struct{}{}:
		defer func(){ <-gifSlots }()
	default:
		return w.ReadFrom(r)
	}
	original, err := io.ReadAll(io.LimitReader(r, maxGIFBytes+1))
	if err != nil { return err }
	if len(original) > maxGIFBytes {
		return w.ReadFrom(io.MultiReader(bytes.NewReader(original), r))
	}
	ctx := context.Background()
	if req := r.Request(); req != nil { ctx = req.Context() }
	converted, err := convertAnimatedGIF(ctx, original)
	if err != nil || len(converted) >= len(original) {
		return w.ReadFrom(bytes.NewReader(original))
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Add("Vary", "Accept")
	w.Header().Del("ETag")
	w.Header().Del("Content-MD5")
	w.Header().Del("Digest")
	w.Header().Del("Content-Digest")
	return w.ReadFrom(bytes.NewReader(converted))
}

func convertAnimatedGIF(ctx context.Context, input []byte) ([]byte, error) {
	config, err := gif.DecodeConfig(bytes.NewReader(input))
	if err != nil { return nil, err }
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxGIFPixels {
		return nil, &os.PathError{Op:"gif dimensions exceed limit", Err:os.ErrInvalid}
	}
	dir, err := os.MkdirTemp("", "compy-gif-")
	if err != nil { return nil, err }
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir,"input.gif"), filepath.Join(dir,"output.webp")
	if err := os.WriteFile(in,input,0600); err != nil { return nil, err }
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// gif2webp handles frame disposal, alpha, delays and loop metadata.
	cmd := exec.CommandContext(ctx,"gif2webp","-q","75","-m","3","-lossy",in,"-o",out)
	if err := cmd.Run(); err != nil { return nil, err }
	f, err := os.Open(out)
	if err != nil { return nil, err }
	defer f.Close()
	// Never return a larger representation or read unbounded converter output.
	data, err := io.ReadAll(io.LimitReader(f, int64(len(input))))
	if err != nil { return nil, err }
	if len(data) >= len(input) || len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, os.ErrInvalid
	}
	return data, nil
}
