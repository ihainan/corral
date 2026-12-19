package convo

import (
	"bytes"
	"encoding/base64"
	"testing"
)

// A picture the parser tells of is had again from its row as it counts it:
// in a message's content, or a message sent while at work (its prompt).
func TestImageOfAsParsed(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfirst")
	jpg := []byte("\xff\xd8\xff\xe0second")
	b := func(d []byte) string { return base64.StdEncoding.EncodeToString(d) }
	row1 := `{"type":"user","uuid":"11111111-2222-3333-4444-555555555555","message":{"role":"user","content":[{"type":"text","text":"看这两张"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b(png) + `"}},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + b(jpg) + `"}}]}}`
	row2 := `{"type":"attachment","uuid":"AAAAAAAA-2222-3333-4444-555555555555","attachment":{"type":"queued_command","commandMode":"prompt","imagePasteIds":[27],"prompt":[{"type":"text","text":"[Image #27] 还有这张"},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + b(jpg) + `"}}]}}`
	c := NewClaude()
	c.Feed(lines(row1, row2))
	var from []string
	for _, e := range c.Since(0) {
		for _, p := range e.Parts {
			if p.Kind == KindImage {
				from = append(from, p.From)
			}
		}
	}
	want := []string{"11111111-2222-3333-4444-555555555555.0", "11111111-2222-3333-4444-555555555555.1", "aaaaaaaa-2222-3333-4444-555555555555.0"}
	if len(from) != 3 || from[0] != want[0] || from[1] != want[1] || from[2] != want[2] {
		t.Fatalf("from: %q", from)
	}
	for i, row := range []string{row1, row1, row2} {
		uuid, n, ok := ImageAt(from[i])
		if !ok {
			t.Fatalf("not read: %q", from[i])
		}
		media, data, err := ImageOf([]byte(row), uuid, n)
		wantData, wantMedia := []byte(jpg), "image/jpeg"
		if i == 0 {
			wantData, wantMedia = png, "image/png"
		}
		if err != nil || media != wantMedia || !bytes.Equal(data, wantData) {
			t.Errorf("%d: %q %q %v", i, media, data, err)
		}
	}
	// (Not that row, or no such picture of it.)
	if _, _, err := ImageOf([]byte(row1), "aaaaaaaa-2222-3333-4444-555555555555", 0); err == nil {
		t.Error("another row's uuid")
	}
	if _, _, err := ImageOf([]byte(row2), "aaaaaaaa-2222-3333-4444-555555555555", 1); err != ErrNoImage {
		t.Errorf("past its pictures: %v", err)
	}
	for _, bad := range []string{"", "x.0", "11111111-2222-3333-4444-555555555555", "11111111-2222-3333-4444-555555555555.64", "11111111-2222-3333-4444-555555555555.-1", "../etc/passwd.0", "step-.0", "step-abc.0", "step-1.64", "step-1.-1"} {
		if _, _, ok := ImageAt(bad); ok {
			t.Errorf("taken: %q", bad)
		}
	}
}

func TestAgyInlineImagesOfAsParsed(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nagy-first")
	jpg := []byte("\xff\xd8\xff\xe0agy-second")
	b := func(d []byte) string { return base64.StdEncoding.EncodeToString(d) }
	row := `{"step_index":12,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>two inline</USER_REQUEST>","media":[{"mime_type":"image/png","uri":"file:///tmp/disk.png"},{"mime_type":"image/png","uri":"","data":"` + b(png) + `"},{"mime_type":"application/pdf","uri":"","data":"` + b([]byte("%PDF")) + `"},{"mime_type":"image/jpeg","uri":"","inline_data":"` + b(jpg) + `"}]}`
	ag := NewAgy()
	ag.Feed(lines(row))
	var from []string
	for _, e := range ag.Since(0) {
		for _, p := range e.Parts {
			if p.Kind == KindImage && p.From != "" {
				from = append(from, p.From)
			}
		}
	}
	if len(from) != 2 || from[0] != "step-12.0" || from[1] != "step-12.1" {
		t.Fatalf("from = %q, want [step-12.0 step-12.1]", from)
	}
	for i, want := range []struct {
		media string
		data  []byte
	}{{"image/png", png}, {"image/jpeg", jpg}} {
		id, n, ok := ImageAt(from[i])
		if !ok || id != "step-12" || n != i {
			t.Fatalf("ImageAt(%q) = %q %d %v", from[i], id, n, ok)
		}
		media, data, err := ImageOf([]byte(row), id, n)
		if err != nil || media != want.media || !bytes.Equal(data, want.data) {
			t.Fatalf("ImageOf(%d) = %q %q %v", i, media, data, err)
		}
	}
	if _, _, err := ImageOf([]byte(row), "step-13", 0); err == nil {
		t.Error("wrong step_index accepted")
	}
	nonUser := `{"step_index":12,"type":"GENERIC","media":[{"mime_type":"image/png","uri":"","data":"` + b(png) + `"}]}`
	if _, _, err := ImageOf([]byte(nonUser), "step-12", 0); err == nil {
		t.Error("non-USER_INPUT row accepted")
	}
	if _, _, err := ImageOf([]byte(row), "step-12", 2); err != ErrNoImage {
		t.Errorf("past inline images: %v", err)
	}
}
