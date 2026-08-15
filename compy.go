package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/barnacs/compy/proxy"
	tc "github.com/barnacs/compy/transcoder"
	"github.com/davidbyttow/govips/v2/vips"
)

var (
	host     = flag.String("host", ":9999", "<host:port>")
	cert     = flag.String("cert", "", "proxy cert path")
	key      = flag.String("key", "", "proxy cert key path")
	clientCA = flag.String("client-ca", "", "client CA path for mutual TLS")
	ca       = flag.String("ca", "", "CA path")
	caKey    = flag.String("cakey", "", "CA key path")
	user     = flag.String("user", "", "proxy user name")
	pass     = flag.String("pass", "", "proxy password")

	brotli          = flag.Int("brotli", 6, "Brotli compression level (0-11)")
	gzip            = flag.Int("gzip", 6, "gzip compression level (0-9)")
	imageConfigPath = flag.String("image-config", "", "path to govips image configuration JSON")
	minify          = flag.Bool("minify", false, "minify css/html/js - WARNING: tends to break the web")
)

func main() {
	if err := run(); err != nil {
		log.Fatalln(err)
	}
}

func run() error {
	flag.Parse()

	if (*ca == "") != (*caKey == "") {
		return fmt.Errorf("must specify both CA certificate and key")
	}

	if (*cert == "") != (*key == "") {
		return fmt.Errorf("must specify both certificate and key")
	}
	if *clientCA != "" && *cert == "" {
		return fmt.Errorf("client CA requires proxy certificate and key")
	}

	if err := vips.Startup(nil); err != nil {
		return fmt.Errorf("start libvips: %w", err)
	}
	defer vips.Shutdown()

	imageConfig := tc.DefaultImageConfig()
	var err error
	if *imageConfigPath != "" {
		imageConfig, err = tc.LoadImageConfig(*imageConfigPath)
		if err != nil {
			return fmt.Errorf("load image configuration: %w", err)
		}
	}

	p := proxy.New(*host, *cert)

	if *ca != "" {
		if err := p.EnableMitm(*ca, *caKey); err != nil {
			fmt.Println("not using mitm:", err)
		}
	}

	// TODO: require cert and key?
	if (*user == "") != (*pass == "") {
		return fmt.Errorf("must specify both user and pass")
	} else {
		p.SetAuthentication(*user, *pass)
	}

	imageTranscoder := tc.NewImageTranscoder(imageConfig)
	for _, mediaType := range []string{
		"image/jpeg", "image/jpg", "image/png", "image/gif", "image/webp", "image/avif", "image/heif",
	} {
		p.AddTranscoder(mediaType, imageTranscoder)
	}

	var ttc proxy.Transcoder
	if *minify {
		ttc = &tc.Zip{tc.NewMinifier(), *brotli, *gzip, false}
	} else {
		ttc = &tc.Zip{&tc.Identity{}, *brotli, *gzip, true}
	}

	p.AddTranscoder("text/css", ttc)
	p.AddTranscoder("text/html", ttc)
	p.AddTranscoder("text/javascript", ttc)
	p.AddTranscoder("application/javascript", ttc)
	p.AddTranscoder("application/x-javascript", ttc)

	c := make(chan os.Signal, 2)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	go func() {
		for range c {
			read := atomic.LoadUint64(&p.ReadCount)
			written := atomic.LoadUint64(&p.WriteCount)
			log.Printf("compy exiting, total transcoded: %d -> %d (%3.1f%%)",
				read, written, float64(written)/float64(read)*100)
			vips.Shutdown()
			os.Exit(0)
		}
	}()

	log.Printf("compy listening on %s", *host)

	if *cert != "" {
		return p.StartTLS(*host, *cert, *key, *clientCA)
	}
	return p.Start(*host)
}
