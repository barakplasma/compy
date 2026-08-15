package transcoder

import "testing"

func TestAcceptsMediaType(t *testing.T) {
	tests := []struct {
		header, candidate string
		want              bool
	}{
		{"", "image/avif", true},
		{"*/*", "image/avif", true},
		{"image/*", "image/webp", true},
		{"image/webp", "image/avif", false},
		{"image/*;q=0.8,image/avif;q=0", "image/avif", false},
		{"*/*;q=0,image/webp;q=0.5", "image/webp", true},
		{"image/avif;q=0.5,image/webp;q=1", "image/avif", true},
	}
	for _, tt := range tests {
		if got := acceptsMediaType(tt.header, tt.candidate); got != tt.want {
			t.Errorf("got %v for %#v", got, tt)
		}
	}
}
