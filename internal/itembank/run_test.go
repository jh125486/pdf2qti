package itembank_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

func TestValidateTimeout_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		timeout time.Duration
		wantErr bool
	}{
		{name: "zero keeps the automatic budget", timeout: 0},
		{name: "positive", timeout: time.Second},
		{name: "negative", timeout: -time.Second, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := itembank.ValidateTimeout(tt.timeout)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateTimeout(%v) error = %v, wantErr %v", tt.timeout, err, tt.wantErr)
			}
		})
	}
}

func TestTimeoutError_Error(t *testing.T) {
	t.Parallel()
	cause := errors.New("poll failed")
	err := &itembank.TimeoutError{Timeout: 90 * time.Second, Step: "uploading the package", Advice: "check it with verify-bank", Err: cause}
	got := err.Error()
	for _, want := range []string{"1m30s", "(--timeout)", "uploading the package", "check it with verify-bank", "poll failed"} {
		if !strings.Contains(got, want) {
			t.Errorf("Error() = %q, missing %q", got, want)
		}
	}
	if !errors.Is(err, cause) {
		t.Error("TimeoutError does not unwrap to its cause")
	}
	var target *itembank.TimeoutError
	if !errors.As(error(err), &target) || target.Step != "uploading the package" {
		t.Errorf("errors.As(TimeoutError) = %v", target)
	}
}
