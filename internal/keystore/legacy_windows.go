package keystore

import (
	"encoding/binary"
	"unicode/utf16"

	"github.com/danieljoos/wincred"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func legacyTarget(account string) string { return account + "." + core.KeychainService }

func legacyGet(account string) string {
	credential, err := wincred.GetGenericCredential(legacyTarget(account))
	if err != nil || len(credential.CredentialBlob)%2 != 0 {
		return ""
	}
	units := make([]uint16, len(credential.CredentialBlob)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(credential.CredentialBlob[2*i:])
	}
	return string(utf16.Decode(units))
}

func legacyDelete(account string) bool {
	credential, err := wincred.GetGenericCredential(legacyTarget(account))
	return err == nil && credential.Delete() == nil
}
