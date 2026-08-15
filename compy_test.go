package main

import (
	. "gopkg.in/check.v1"

	"bytes"
	gzipp "compress/gzip"
	"encoding/base64"
	"image"
	"image/color"
	jpegp "image/jpeg"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/ahmetb/go-httpbin"
	"github.com/barnacs/compy/proxy"
	tc "github.com/barnacs/compy/transcoder"
	"github.com/davidbyttow/govips/v2/vips"
	brotlidec "gopkg.in/kothar/brotli-go.v0/dec"
)

func TestMain(m *testing.M) {
	if err := vips.Startup(nil); err != nil {
		panic(err)
	}
	code := m.Run()
	vips.Shutdown()
	os.Exit(code)
}

func Test(t *testing.T) {
	TestingT(t)
}

type CompyTest struct {
	client *http.Client
	server *httptest.Server
	proxy  *proxy.Proxy
}

var _ = Suite(&CompyTest{})

func (s *CompyTest) SetUpSuite(c *C) {
	s.server = httptest.NewServer(httpbin.GetMux())

	s.proxy = proxy.New("localhost"+*host, "")
	imageTranscoder := tc.NewImageTranscoder(tc.DefaultImageConfig())
	for _, mediaType := range []string{
		"image/jpeg", "image/jpg", "image/png", "image/gif", "image/webp", "image/avif", "image/heif",
	} {
		s.proxy.AddTranscoder(mediaType, imageTranscoder)
	}
	s.proxy.AddTranscoder("text/html", &tc.Zip{&tc.Identity{}, *brotli, *gzip, true})
	go func() {
		err := s.proxy.Start(*host)
		if err != nil {
			c.Fatal(err)
		}
	}()

	proxyUrl := &url.URL{Scheme: "http", Host: "localhost" + *host}
	tr := &http.Transport{
		DisableCompression: true,
		Proxy:              http.ProxyURL(proxyUrl),
	}
	s.client = &http.Client{Transport: tr}
}

func (s *CompyTest) TearDownSuite(c *C) {
	s.server.Close()

	// TODO: Go 1.8 will provide http.Server.Shutdown for proxy.Proxy
}

func (s *CompyTest) TestHttpBin(c *C) {
	resp, err := s.client.Get(s.server.URL + "/status/200")
	c.Assert(err, IsNil)
	c.Assert(resp.StatusCode, Equals, 200)
}

func (s *CompyTest) TestNoGzip(c *C) {
	resp, err := http.Get(s.server.URL + "/html")
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 200)
	c.Assert(resp.Header.Get("Content-Encoding"), Equals, "")

	_, err = gzipp.NewReader(resp.Body)
	c.Assert(err, NotNil)
}

func (s *CompyTest) TestGzip(c *C) {
	req, err := http.NewRequest("GET", s.server.URL+"/html", nil)
	c.Assert(err, IsNil)
	req.Header.Add("Accept-Encoding", "gzip")

	resp, err := s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 200)
	c.Assert(resp.Header.Get("Content-Encoding"), Equals, "gzip")

	gzr, err := gzipp.NewReader(resp.Body)
	c.Assert(err, IsNil)
	defer gzr.Close()
	_, err = ioutil.ReadAll(gzr)
	c.Assert(err, IsNil)
}

func (s *CompyTest) TestBrotli(c *C) {
	req, err := http.NewRequest("GET", s.server.URL+"/html", nil)
	c.Assert(err, IsNil)
	req.Header.Add("Accept-Encoding", "br, gzip")

	resp, err := s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 200)
	c.Assert(resp.Header.Get("Content-Encoding"), Equals, "br")

	brr := brotlidec.NewBrotliReader(resp.Body)
	defer brr.Close()
	_, err = ioutil.ReadAll(brr)
	c.Assert(err, IsNil)
}

func (s *CompyTest) TestGovipsImageNegotiation(c *C) {
	original := testJPEG(c)
	response, body := s.getImage(c, original, "image/jpeg", "image/webp,image/jpeg")
	c.Assert(response.StatusCode, Equals, http.StatusOK)
	c.Assert(response.Header.Get("Content-Type"), Equals, "image/webp")
	c.Assert(bytes.Equal(body, original), Equals, false)
	assertVipsImage(c, body)
}

func (s *CompyTest) TestGovipsImageJpgAlias(c *C) {
	original := testJPEG(c)
	response, body := s.getImage(c, original, "image/jpg", "image/webp")
	c.Assert(response.StatusCode, Equals, http.StatusOK)
	c.Assert(response.Header.Get("Content-Type"), Equals, "image/webp")
	c.Assert(bytes.Equal(body, original), Equals, false)
	assertVipsImage(c, body)
}

func (s *CompyTest) TestGovipsMalformedImagePassesThrough(c *C) {
	original := []byte("this is not an image")
	response, body := s.getImage(c, original, "image/jpeg", "image/webp")
	c.Assert(response.StatusCode, Equals, http.StatusOK)
	c.Assert(bytes.Equal(body, original), Equals, true)
	c.Assert(response.Header.Get("Content-Type"), Equals, "image/jpeg")
	c.Assert(response.Header.Get("ETag"), Equals, "\"original\"")
}

func (s *CompyTest) getImage(c *C, contents []byte, contentType, accept string) (*http.Response, []byte) {
	c.Helper()
	origin := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", contentType)
		writer.Header().Set("ETag", "\"original\"")
		writer.Write(contents)
	}))
	c.Cleanup(origin.Close)

	request, err := http.NewRequest(http.MethodGet, origin.URL, nil)
	c.Assert(err, IsNil)
	request.Header.Set("Accept", accept)
	response, err := s.client.Do(request)
	c.Assert(err, IsNil)
	c.Cleanup(func() { response.Body.Close() })
	body, err := ioutil.ReadAll(response.Body)
	c.Assert(err, IsNil)
	return response, body
}

func testJPEG(c *C) []byte {
	c.Helper()
	image := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			image.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x ^ y), A: 255})
		}
	}
	contents := new(bytes.Buffer)
	err := jpegp.Encode(contents, image, &jpegp.Options{Quality: 100})
	c.Assert(err, IsNil)
	return contents.Bytes()
}

func assertVipsImage(c *C, contents []byte) {
	c.Helper()
	params := vips.NewImportParams()
	image, err := vips.LoadImageFromBuffer(contents, params)
	c.Assert(err, IsNil)
	c.Cleanup(func() { image.Close() })
}

func (s *CompyTest) TestAuthentication(c *C) {
	s.proxy.SetAuthentication("user", "pass")
	defer s.proxy.SetAuthentication("", "")

	// no password
	resp, err := s.client.Get(s.server.URL + "/status/200")
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 407)

	// incorrect password
	req, err := http.NewRequest("GET", s.server.URL+"/status/200", nil)
	c.Assert(err, IsNil)
	req.Header.Add("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("wrong:bad")))

	resp, err = s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 407)

	// correct password
	req, err = http.NewRequest("GET", s.server.URL+"/status/200", nil)
	c.Assert(err, IsNil)
	req.Header.Add("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pass")))

	resp, err = s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 200)
}

func (s *CompyTest) TestAdmin(c *C) {
	resp, err := s.client.Get("http://localhost" + *host)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 200)

	resp, err = s.client.Get("http://localhost" + *host + "/cacert")
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 404)

	resp, err = s.client.Get("http://localhost" + *host + "/fake")
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.StatusCode, Equals, 501)
}
