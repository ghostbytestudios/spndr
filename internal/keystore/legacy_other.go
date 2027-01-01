//go:build !windows

package keystore

func legacyGet(string) string { return "" }

func legacyDelete(string) bool { return false }
