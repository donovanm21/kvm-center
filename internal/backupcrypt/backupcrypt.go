// Package backupcrypt is the format of encrypted backups. The server writes
// them, and kvmctl opens them without a server.
//
//	"KVMCB1\n"          magic
//	16 bytes            PBKDF2 salt
//	12 bytes            AES-GCM nonce
//	rest                ciphertext and tag
//
// The key is PBKDF2-SHA256 of the passphrase with 200 000 rounds. The whole
// tarball is one GCM message, so a changed file is refused.
package backupcrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
)

const (
	magic    = "KVMCB1\n"
	saltLen  = 16
	nonceLen = 12
	rounds   = 200_000
	keyLen   = 32
)

func seal(pass string, salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, pass, salt, rounds, keyLen)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt returns plain in an envelope that pass opens.
func Encrypt(plain []byte, pass string) ([]byte, error) {
	head := make([]byte, saltLen+nonceLen)
	if _, err := rand.Read(head); err != nil {
		return nil, err
	}
	gcm, err := seal(pass, head[:saltLen])
	if err != nil {
		return nil, err
	}
	out := append([]byte(magic), head...)
	return gcm.Seal(out, head[saltLen:], plain, nil), nil
}

// Decrypt opens an envelope.
func Decrypt(envelope []byte, pass string) ([]byte, error) {
	rest, ok := bytes.CutPrefix(envelope, []byte(magic))
	if !ok {
		return nil, errors.New("this is not an encrypted KVM Center backup")
	}
	if len(rest) <= saltLen+nonceLen {
		return nil, fmt.Errorf("the file is cut off after %d bytes", len(envelope))
	}
	gcm, err := seal(pass, rest[:saltLen])
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, rest[saltLen:saltLen+nonceLen], rest[saltLen+nonceLen:], nil)
	if err != nil {
		return nil, errors.New("wrong passphrase, or the file is damaged")
	}
	return plain, nil
}
