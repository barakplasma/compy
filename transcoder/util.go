package transcoder

import (
	"net/http"
	"mime"
	"strconv"
	"strings"
)

func SupportsWebP(headers http.Header) bool {
	for _, v := range strings.Split(headers.Get("Accept"), ",") {
		media, params, err := mime.ParseMediaType(strings.TrimSpace(v))
		if err == nil && media == "image/webp" {
			if q, ok := params["q"]; ok {
				quality, err := strconv.ParseFloat(q,64)
				if err != nil || quality <= 0 || quality > 1 { continue }
			}
			return true
		}
	}
	return false
}
