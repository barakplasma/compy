package transcoder

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"math/rand"
	"net/http"
	"os/exec"
	"testing"
)

func TestAnimatedGIF(t *testing.T) {
	if _, err := exec.LookPath("gif2webp"); err != nil { t.Skip("gif2webp not installed") }
	palette := make(color.Palette, 256)
	for i := range palette { palette[i] = color.RGBA{uint8(i), uint8(i), uint8(i), 255} }
	rng := rand.New(rand.NewSource(42))
	anim := &gif.GIF{LoopCount: 0}
	for frame := 0; frame < 3; frame++ {
		img := image.NewPaletted(image.Rect(0,0,256,256),palette)
		for i := range img.Pix { img.Pix[i] = uint8(rng.Intn(256)) }
		anim.Image = append(anim.Image,img)
		anim.Delay = append(anim.Delay, 10+frame*5)
	}
	var original bytes.Buffer
	if err := gif.EncodeAll(&original,anim); err != nil { t.Fatal(err) }
	data, err := convertAnimatedGIF(context.Background(),original.Bytes())
	if err != nil { t.Fatal(err) }
	if len(data) >= original.Len() { t.Fatal("conversion did not save bytes") }
	frames := 0
	for offset := 12; offset+8 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[offset+4:offset+8]))
		end := offset+8+size
		if end > len(data) { t.Fatal("invalid RIFF chunk") }
		if string(data[offset:offset+4]) == "ANMF" {
			if size < 16 || frames >= len(anim.Delay) { t.Fatal("invalid frame") }
			duration := int(data[offset+20]) | int(data[offset+21])<<8 | int(data[offset+22])<<16
			if duration != anim.Delay[frames]*10 { t.Fatalf("frame duration %d",duration) }
			frames++
		}
		offset = end+(size%2)
	}
	if frames != len(anim.Image) { t.Fatalf("expected %d frames, got %d",len(anim.Image),frames) }
}

func TestWebPAccept(t *testing.T) {
	for _, tc := range []struct{ accept string; want bool }{
		{"image/jpeg, image/webp;q=0.8",true},
		{"image/webp;q=0",false},
		{"image/*",false},
	} {
		h := http.Header{"Accept":{tc.accept}}
		if SupportsWebP(h) != tc.want { t.Errorf("accept %q",tc.accept) }
	}
}
