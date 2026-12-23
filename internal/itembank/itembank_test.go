package itembank_test

import (
	"testing"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

func TestNormalizeBankName_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, in, want string
		wantErr        bool
	}{
		{name: "plain", in: "ABS Chapter 1", want: "ABS Chapter 1"},
		{name: "trimmed", in: "  ABS Chapter 1\n", want: "ABS Chapter 1"},
		{name: "double space inside", in: "ABS  Chapter 1", wantErr: true},
		{name: "tab inside", in: "ABS\tChapter 1", wantErr: true},
		{name: "newline inside", in: "ABS\nChapter 1", wantErr: true},
		{name: "blank", in: "  ", wantErr: true},
		{name: "unset", in: "", want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := itembank.NormalizeBankName(tt.in)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("NormalizeBankName(%q) = %q, %v; want %q, err=%v", tt.in, got, err, tt.want, tt.wantErr)
			}
		})
	}
}
