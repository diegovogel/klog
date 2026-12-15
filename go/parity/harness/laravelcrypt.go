package harness

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// Laravel's Encrypter format for AES-256-CBC (the "encrypted" model casts):
// base64(json{iv, value, mac, tag}) where iv and value are base64 strings and
// mac = HMAC-SHA256(iv || value, key) over those base64 strings.

type laravelPayload struct {
	IV    string `json:"iv"`
	Value string `json:"value"`
	MAC   string `json:"mac"`
	Tag   string `json:"tag"`
}

func parseAppKey(appKey string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(appKey, "base64:"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("APP_KEY must be base64: plus 32 bytes")
	}
	return key, nil
}

// LaravelEncrypt encrypts a string the way Crypt::encryptString does.
func LaravelEncrypt(appKey, plaintext string) (string, error) {
	key, err := parseAppKey(appKey)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	pad := aes.BlockSize - len(plaintext)%aes.BlockSize
	data := append([]byte(plaintext), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)

	p := laravelPayload{IV: base64.StdEncoding.EncodeToString(iv), Value: base64.StdEncoding.EncodeToString(data)}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(p.IV + p.Value))
	p.MAC = hex.EncodeToString(mac.Sum(nil))
	j, _ := json.Marshal(p)
	return base64.StdEncoding.EncodeToString(j), nil
}

// LaravelDecrypt reverses LaravelEncrypt and Crypt::encryptString.
func LaravelDecrypt(appKey, payload string) (string, error) {
	key, err := parseAppKey(appKey)
	if err != nil {
		return "", err
	}
	j, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", err
	}
	var p laravelPayload
	if err := json.Unmarshal(j, &p); err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(p.IV + p.Value))
	want, _ := hex.DecodeString(p.MAC)
	if !hmac.Equal(mac.Sum(nil), want) {
		return "", errors.New("MAC mismatch")
	}
	iv, err := base64.StdEncoding.DecodeString(p.IV)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(p.Value)
	if err != nil {
		return "", err
	}
	if len(iv) != aes.BlockSize || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return "", errors.New("malformed payload")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(data) {
		return "", errors.New("bad padding")
	}
	return string(data[:len(data)-pad]), nil
}
