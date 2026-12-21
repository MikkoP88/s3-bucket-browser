package i18n

import "syscall"

// uiLanguage answers the desktop's own UI language (the language the
// user chose for Windows), "" when it is not one of the desktop's
// fifteen — the caller falls back to English. kernel32 through the
// syscall package: no cgo, no dependency.
func uiLanguage() string {
	p := syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage")
	r, _, err := p.Call()
	if err != nil && err != syscall.Errno(0) {
		return ""
	}
	primary := uint(r) & 0x3ff // LANGID's low ten bits: the primary language
	switch primary {
	case 0x09:
		return "en"
	case 0x0b:
		return "fi"
	case 0x1d:
		return "sv"
	case 0x07:
		return "de"
	case 0x0c:
		return "fr"
	case 0x0a:
		return "es"
	case 0x16:
		return "pt"
	case 0x10:
		return "it"
	case 0x13:
		return "nl"
	case 0x15:
		return "pl"
	case 0x19:
		return "ru"
	case 0x1f:
		return "tr"
	case 0x04:
		return "zh"
	case 0x11:
		return "ja"
	case 0x12:
		return "ko"
	}
	return ""
}
