package archive

import (
	"bytes"
	"compress/bzip2"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestAdditionalTarFormats(t *testing.T) {
	bz, err := base64.StdEncoding.DecodeString("QlpoOTFBWSZTWVt7SQoAAG3bgMmAQABdgAAIYmSeAAgIIABUNKepgAmBpqCSKZBp6QAyX7yHQg6kCEUbyMyNdMUCGBiHE7CN3QOto+fNb6YTcVPiBFVZERAfi7kinChILb2khQA=")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(bz)))
	if err != nil {
		t.Fatal(err)
	}
	z, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	for f, data := range map[Format][]byte{FormatTarBZ2: bz, FormatTarZST: z.EncodeAll(raw, nil)} {
		root := t.TempDir()
		if err := Extract(t.Context(), bytes.NewReader(data), root, f, DefaultLimits()); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(root, "hello")); err != nil || string(b) != "hi" {
			t.Fatal(err)
		}
		for _, bad := range [][]byte{data[:len(data)/2], []byte("not a tarball")} {
			if Extract(t.Context(), bytes.NewReader(bad), t.TempDir(), f, DefaultLimits()) == nil {
				t.Fatal("accepted corrupt input")
			}
		}
	}
}
