package sysinfo

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

const sampleBrand = " \tIntel(R)  Core(TM) Ultra 9\u00a0290HX Plus\r\n"

func TestReadableModel(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{sampleBrand, "Intel Core Ultra 9 290HX Plus"},
		{" AMD® Ryzen™\t7 (c) 9800X3D ", "AMD Ryzen 7 9800X3D"},
		{"Example(r) Core(tM) @ 3.40GHz", "Example Core @ 3.40GHz"},
		{"(TM) \t®", ""},
	} {
		if got := readableModel(tc.raw); got != tc.want {
			t.Errorf("readableModel(%q) = %q; want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSanitizeModelForFilename(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{sampleBrand, "Intel_Core_Ultra_9_290HX_Plus"},
		{"AMD® Ryzen™ 9", "AMD_Ryzen_9"},
		{"  Model<>:\"/\\|?*\x00\x1f _3.40 GHz... \t", "Model_3.40_GHz"},
		{"CPU 型号", "CPU_型号"},
		{"", "CPU"},
		{"..? \u2003 (R) /...", "CPU"},
		{"CoN", "_CoN"},
		{"prn.", "_prn"},
		{"AUX.csv", "_AUX.csv"},
		{" nul.tar.gz  ", "_nul.tar.gz"},
		{"COM².txt", "_COM².txt"},
		{"lPt9", "_lPt9"},
		{"CONIN$", "_CONIN$"},
		{"CONOUT$", "_CONOUT$"},
		{"COM10", "COM10"},
		{"AUXiliary", "AUXiliary"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			if got := SanitizeModelForFilename(tc.raw); got != tc.want {
				t.Fatalf("SanitizeModelForFilename(%q) = %q; want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSanitizeModelCSVExample(t *testing.T) {
	const suffix = "_24C_Test1-24C_20261210_173045.csv"
	const want = "Intel_Core_Ultra_9_290HX_Plus_24C_Test1-24C_20261210_173045.csv"
	if got := SanitizeModelForFilename(sampleBrand) + suffix; got != want {
		t.Fatalf("CSV filename = %q; want %q", got, want)
	}
}

func TestSanitizeModelFilenameLength(t *testing.T) {
	// Allow three 19-digit decimal counts (the largest positive int on
	// 64-bit Windows), a timestamp, and the temporary-file extension.
	const suffix = "_9223372036854775807C_Test9223372036854775807-9223372036854775807C_20261210_173045.csv.tmp"
	for _, input := range []string{
		strings.Repeat("a", 300),
		strings.Repeat("😀", 200),
		"cOm¹." + strings.Repeat("😀", 200),
	} {
		got := SanitizeModelForFilename(input)
		if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
			t.Fatalf("truncation split a Unicode code point: %q", got)
		}
		if n := len(utf16.Encode([]rune(got + suffix))); n > 255 {
			t.Errorf("complete temporary CSV filename is %d UTF-16 units; limit is 255", n)
		}
		if len([]rune(got)) < 70 {
			t.Errorf("truncation discarded too much of the CPU name: %q", got)
		}
		if strings.HasPrefix(input, "cOm¹.") && !strings.HasPrefix(got, "_cOm¹.") {
			t.Errorf("truncated device-name stem was not escaped: %q", got)
		}
	}
}
