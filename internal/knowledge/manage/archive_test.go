package manage

import (
	"archive/zip"
	"bytes"
	"context"
	"testing"
)

func TestPublicationArchiveBoundsAndRequiredArtifacts(t *testing.T) {
	t.Run("expanded size", func(t *testing.T) {
		entry := &zip.File{FileHeader: zip.FileHeader{UncompressedSize64: maxArchiveBytes + 1}}
		if _, err := readArchiveEntry(entry, maxArchiveBytes); err == nil {
			t.Fatal("an entry outside the decompressed budget was accepted")
		}
	})
	t.Run("original source", func(t *testing.T) {
		var data bytes.Buffer
		archive := zip.NewWriter(&data)
		for name, text := range map[string]string{
			"letter/meta.json":     "{\"original_name\":\"reply.md\"}",
			"letter/CHUNKS.toml":   "[[chunks]]\nid=\"000\"",
			"letter/chunks/000.md": "reply passage",
			"letter/document.md":   "reply passage",
		} {
			file, err := archive.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		reader, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodePublicationArchive(context.Background(), reader); err == nil {
			t.Fatal("publication archive without original source was accepted")
		}
	})
}
