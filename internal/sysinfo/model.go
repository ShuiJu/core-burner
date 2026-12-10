package sysinfo

import (
	"strings"
	"unicode"
)

var trademarks = strings.NewReplacer(
	"(R)", "", "(r)", "", "®", "",
	"(TM)", "", "(tm)", "", "(Tm)", "", "(tM)", "", "™", "",
	"(C)", "", "(c)", "", "©", "",
)

func readableModel(name string) string {
	return strings.Join(strings.Fields(trademarks.Replace(name)), " ")
}

// Leave 95 UTF-16 code units within the 255-unit filename-component limit for
// the core counts, stage range, timestamp, and .csv or .csv.tmp suffix.
const maxModelFilenameUnits = 160

// SanitizeModelForFilename makes a Windows-safe CPU model filename component.
// A name with no usable characters becomes "CPU".
func SanitizeModelForFilename(name string) string {
	var out strings.Builder
	units := 0
	separator := true
	for _, r := range trademarks.Replace(name) {
		if r == '_' || unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*`, r) {
			if separator {
				continue
			}
			r = '_'
		} else if out.Len() == 0 && r == '.' {
			continue
		}
		width := 1
		if r > 0xffff {
			width = 2
		}
		// Reserve one unit in case the resulting stem needs a device-name escape.
		if units+width >= maxModelFilenameUnits {
			break
		}
		out.WriteRune(r)
		units += width
		separator = r == '_'
	}

	name = strings.TrimRight(out.String(), "._")
	if name == "" {
		return "CPU"
	}
	if isDeviceName(name) {
		return "_" + name
	}
	return name
}

func isDeviceName(name string) bool {
	// A device name remains reserved even when followed by an extension.
	stem, _, _ := strings.Cut(name, ".")
	switch stem = strings.ToUpper(stem); stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
		switch stem[3:] {
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}
