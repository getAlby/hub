package api

import (
	"archive/zip"
	"testing"
)

func TestRestoreRejectsOversizedUncompressedEntry(t *testing.T) {
	f := &zip.File{FileHeader: zip.FileHeader{
		Name:               "big",
		UncompressedSize64: maxRestoredFileSize + 1,
	}}
	if err := checkRestoreZipEntrySize(f, 0); err == nil {
		t.Fatal("oversized uncompressed entry must be rejected")
	}
}

func TestRestoreRejectsOversizedExtractedTotal(t *testing.T) {
	f := &zip.File{FileHeader: zip.FileHeader{
		Name:               "small",
		UncompressedSize64: 1,
	}}
	if err := checkRestoreZipEntrySize(f, maxRestoredTotalSize); err == nil {
		t.Fatal("cumulative extracted size must be bounded")
	}
}
