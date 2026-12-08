package access

import (
	"crypto/rsa"

	"golang.org/x/crypto/ssh"
)

func rsaBits(k ssh.CryptoPublicKey) int {
	if pk, ok := k.CryptoPublicKey().(*rsa.PublicKey); ok {
		return pk.N.BitLen()
	}
	return 0
}
