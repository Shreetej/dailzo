package utils

import (
	"strings"
	"testing"
)

func TestBuildMail(t *testing.T) {
	msg, err := buildMail("trdin@example.com", "p@example.com", "أكمل التسجيل", "Hi,\nline two")
	if err != nil {
		t.Fatal(err)
	}
	head, body, ok := strings.Cut(msg, "\r\n\r\n")
	if !ok {
		t.Fatalf("no header/body break: %q", msg)
	}
	for _, want := range []string{"From: trdin@example.com", "To: p@example.com", "Subject: =?utf-8?q?", "Content-Type: text/plain; charset=UTF-8"} {
		if !strings.Contains(head, want) {
			t.Errorf("headers lack %q:\n%s", want, head)
		}
	}
	if body != "Hi,\r\nline two" {
		t.Errorf("body = %q", body)
	}
	for _, bad := range [][3]string{
		{"a@x", "b@y", "Hi\r\nBcc: c@z"},
		{"a@x", "b@y\nBcc: c@z", "Hi"},
	} {
		if _, err := buildMail(bad[0], bad[1], bad[2], "x"); err == nil {
			t.Errorf("accepted a header break: %q", bad)
		}
	}
}
