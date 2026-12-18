package proxy

import (
	"bytes"
	"compress/zlib"
	"io"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestZlibStreamMultiMessageRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	zw := zlib.NewWriter(&wire)

	msgs := []string{
		`{"op":10,"d":{"heartbeat_interval":41250}}`,
		`{"op":0,"t":"READY","d":{"v":9,"user":{"id":"123","username":"phoenix"}}}`,
		`{"op":0,"t":"MESSAGE_CREATE","d":{"id":"999","content":"hello world"}}`,
	}

	var stream bytes.Buffer
	var zr io.ReadCloser
	var err error

	for i, m := range msgs {
		wire.Reset()
		if _, err := zw.Write([]byte(m)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Flush(); err != nil {
			t.Fatal(err)
		}
		chunk := wire.Bytes()
		if len(chunk) < 4 || !bytes.Equal(chunk[len(chunk)-4:], []byte{0x00, 0x00, 0xff, 0xff}) {
			t.Fatalf("msg %d missing zlib sync flush suffix", i)
		}
		stream.Write(chunk)
		if zr == nil {
			zr, err = zlib.NewReader(&stream)
			if err != nil {
				t.Fatal(err)
			}
		}
		out := make([]byte, len(m))
		if _, err := io.ReadFull(zr, out); err != nil {
			t.Fatalf("msg %d read failed: %v", i, err)
		}
		if string(out) != m {
			t.Fatalf("msg %d mismatch: got %q want %q", i, string(out), m)
		}
	}
}

func TestZstdStreamMultiMessageRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	enc, err := zstd.NewWriter(&wire, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}

	msgs := []string{
		`{"op":10,"d":{"heartbeat_interval":41250}}`,
		`{"op":0,"t":"MESSAGE_CREATE","d":{"id":"1","content":"test zstd-stream frame 2"}}`,
	}

	var combined bytes.Buffer
	for _, m := range msgs {
		wire.Reset()
		if _, err := enc.Write([]byte(m)); err != nil {
			t.Fatal(err)
		}
		if err := enc.Flush(); err != nil {
			t.Fatal(err)
		}
		if wire.Len() == 0 {
			t.Fatal("empty zstd flushed chunk")
		}
		combined.Write(wire.Bytes())
	}
	wire.Reset()
	_ = enc.Close()
	combined.Write(wire.Bytes())

	dec, err := zstd.NewReader(&combined)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	all, err := io.ReadAll(dec)
	if err != nil {
		t.Fatal(err)
	}
	want := msgs[0] + msgs[1]
	if string(all) != want {
		t.Fatalf("zstd stream mismatch: got %q want %q", string(all), want)
	}
}
