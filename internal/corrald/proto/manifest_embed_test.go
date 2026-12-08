package proto

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedManifestRecordMatchesDefaultManifest(t *testing.T) {
	wantBytes, err := MarshalManifest(DefaultManifest())
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	wantHash, err := ManifestSHA256(DefaultManifest())
	if err != nil {
		t.Fatalf("ManifestSHA256: %v", err)
	}

	tmp := filepath.Join(t.TempDir(), "fake-corrald")
	payload := append([]byte("\x7fELF\x02\x01\x01\x00"), []byte(EmbeddedManifestRecord())...)
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if !IsELFFile(tmp) {
		t.Fatal("expected IsELFFile true")
	}
	got, found, err := ExtractEmbeddedManifest(tmp)
	if err != nil {
		t.Fatalf("ExtractEmbeddedManifest: %v", err)
	}
	if !found {
		t.Fatal("expected embedded manifest to be found")
	}
	gotBytes, err := MarshalManifest(got)
	if err != nil {
		t.Fatalf("MarshalManifest(got): %v", err)
	}
	gotHash, err := ManifestSHA256(got)
	if err != nil {
		t.Fatalf("ManifestSHA256(got): %v", err)
	}
	if gotHash != wantHash || string(gotBytes) != string(wantBytes) {
		t.Fatalf("embeddedDefaultManifestRecord drifted from DefaultManifest():\ngot:  %s\nwant: %s", string(gotBytes), string(wantBytes))
	}
}
