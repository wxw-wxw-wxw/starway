package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestSubmissionHTMLSourceContract(t *testing.T) {
	html := []byte("<!doctype html><html><body>synthetic source</body></html>\n")
	for _, declared := range []string{"text/html", "text/plain", "application/octet-stream"} {
		t.Run("valid_"+declared, func(t *testing.T) {
			service, deps := newSubmissionServiceTestFixture()
			created, err := service.SubmitAssignment(context.Background(), submissionTestUserID,
				submissionTestAssignmentID, SubmitAssignmentInput{Files: []SubmissionFileInput{
					newSubmissionTestFile("source.html", declared, html),
				}})
			if err != nil || created == nil || deps.writer.calls != 1 {
				t.Fatalf("valid HTML source must be stored as an attachment: err=%v", err)
			}
		})
	}
	for _, tc := range []struct {
		name, filename, declared string
		data                     []byte
	}{
		{"html_not_pdf", "source.pdf", "application/pdf", html},
		{"html_not_png", "source.png", "image/png", html},
		{"html_not_json", "source.json", "application/json", html},
		{"html_declared_image", "source.html", "image/png", html},
		{"html_declared_json", "source.html", "application/json", html},
		{"svg_not_html", "source.html", "text/html", []byte("<?xml version=\"1.0\"?><svg></svg>")},
		{"binary_not_html", "source.html", "text/html", []byte{'M', 'Z', 0, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSubmissionFileType(tc.filename, tc.declared, http.DetectContentType(tc.data))
			if !errors.Is(err, ErrUnsupportedSubmissionFileType) {
				t.Fatalf("mismatched or active non-HTML format must still fail: %v", err)
			}
		})
	}
}
