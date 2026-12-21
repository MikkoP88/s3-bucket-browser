//go:build !windows

package i18n

// uiLanguage answers "" off Windows: the unix locale variables are the
// environment's own answer there (Detect reads them first).
func uiLanguage() string { return "" }
