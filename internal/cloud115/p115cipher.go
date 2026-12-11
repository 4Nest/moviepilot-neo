package cloud115

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
)

const (
	p115RSABlockSize = 128
	p115RSAHexMod    = "8686980c0f5a24c4b9d43020cd2c22703ff3f450756529058b1cf88f09b8602136477198a6e2683149659bd122c33592fdb5ad47944ad1ea4d36c6b172aad6338c3bb6ac6227502d010993ac967d1aef00f0c8e038de2e4d3bc2ec368af2e9f10a6f1eda4f7262f136420c07c331b871bf139f74f3010e3c4fe57df3afb71683"
	p115RSAPubExp    = 0x10001
)

var (
	p115PubN *big.Int
	p115PubE = big.NewInt(p115RSAPubExp)

	p115GKts = [144]byte{
		0xf0, 0xe5, 0x69, 0xae, 0xbf, 0xdc, 0xbf, 0x8a, 0x1a, 0x45, 0xe8, 0xbe, 0x7d, 0xa6, 0x73, 0xb8,
		0xde, 0x8f, 0xe7, 0xc4, 0x45, 0xda, 0x86, 0xc4, 0x9b, 0x64, 0x8b, 0x14, 0x6a, 0xb4, 0xf1, 0xaa,
		0x38, 0x01, 0x35, 0x9e, 0x26, 0x69, 0x2c, 0x86, 0x00, 0x6b, 0x4f, 0xa5, 0x36, 0x34, 0x62, 0xa6,
		0x2a, 0x96, 0x68, 0x18, 0xf2, 0x4a, 0xfd, 0xbd, 0x6b, 0x97, 0x8f, 0x4d, 0x8f, 0x89, 0x13, 0xb7,
		0x6c, 0x8e, 0x93, 0xed, 0x0e, 0x0d, 0x48, 0x3e, 0xd7, 0x2f, 0x88, 0xd8, 0xfe, 0xfe, 0x7e, 0x86,
		0x50, 0x95, 0x4f, 0xd1, 0xeb, 0x83, 0x26, 0x34, 0xdb, 0x66, 0x7b, 0x9c, 0x7e, 0x9d, 0x7a, 0x81,
		0x32, 0xea, 0xb6, 0x33, 0xde, 0x3a, 0xa9, 0x59, 0x34, 0x66, 0x3b, 0xaa, 0xba, 0x81, 0x60, 0x48,
		0xb9, 0xd5, 0x81, 0x9c, 0xf8, 0x6c, 0x84, 0x77, 0xff, 0x54, 0x78, 0x26, 0x5f, 0xbe, 0xe8, 0x1e,
		0x36, 0x9f, 0x34, 0x80, 0x5c, 0x45, 0x2c, 0x9b, 0x76, 0xd5, 0x1b, 0x8f, 0xcc, 0xc3, 0xb8, 0xf5,
	}
	p115GKeyL = []byte{0x78, 0x06, 0xad, 0x4c, 0x33, 0x86, 0x5d, 0x18, 0x4c, 0x01, 0x3f, 0x46}
	p115RSAKey = []byte{0x8d, 0xa5, 0xa5, 0x8d}
)

func init() {
	n, ok := new(big.Int).SetString(p115RSAHexMod, 16)
	if !ok {
		panic("cloud115: invalid 115 RSA public modulus")
	}
	p115PubN = n
}

// p115XOR 按照 115 客户端约定执行头余数对齐 + 分块异或，确保与 p115cipher.util.xor 逐字节一致。
func p115XOR(src, key []byte) []byte {
	if len(src) == 0 || len(key) == 0 {
		return append([]byte(nil), src...)
	}
	out := make([]byte, len(src))
	rem := len(src) & 0b11
	for i := 0; i < rem; i++ {
		out[i] = src[i] ^ key[i%len(key)]
	}
	for pos := rem; pos < len(src); pos += len(key) {
		end := pos + len(key)
		if end > len(src) {
			end = len(src)
		}
		for j := pos; j < end; j++ {
			out[j] = src[j] ^ key[j-pos]
		}
	}
	return out
}

func p115Reverse(src []byte) []byte {
	out := make([]byte, len(src))
	for i, b := range src {
		out[len(src)-1-i] = b
	}
	return out
}

func p115RSAGenKey(randKey []byte, skLen int) []byte {
	xorKey := make([]byte, skLen)
	length := skLen * (skLen - 1)
	index := 0
	for i := 0; i < skLen; i++ {
		x := byte(int(randKey[i]) + int(p115GKts[index]))
		xorKey[i] = p115GKts[length] ^ x
		length -= skLen
		index += skLen
	}
	return xorKey
}

func p115PadPKCS1v15(chunk []byte, blockSize int) *big.Int {
	padded := make([]byte, blockSize)
	padded[0] = 0x00
	padLen := blockSize - 2 - len(chunk)
	for i := 1; i < 1+padLen; i++ {
		padded[i] = 0x02
	}
	padded[1+padLen] = 0x00
	copy(padded[2+padLen:], chunk)
	return new(big.Int).SetBytes(padded)
}

func p115RSAEncryptBlocks(data []byte, n, e *big.Int) []byte {
	maxChunk := p115RSABlockSize - 11
	var out []byte
	for start := 0; start < len(data); start += maxChunk {
		end := start + maxChunk
		if end > len(data) {
			end = len(data)
		}
		m := p115PadPKCS1v15(data[start:end], p115RSABlockSize)
		c := new(big.Int).Exp(m, e, n)
		block := make([]byte, p115RSABlockSize)
		c.FillBytes(block)
		out = append(out, block...)
	}
	return out
}

func p115RSADecryptBlocks(cipherData []byte, n, e *big.Int) ([]byte, error) {
	if len(cipherData) == 0 || len(cipherData)%p115RSABlockSize != 0 {
		return nil, fmt.Errorf("cloud115: 非法 RSA 密文长度 %d", len(cipherData))
	}
	var out []byte
	for start := 0; start < len(cipherData); start += p115RSABlockSize {
		c := new(big.Int).SetBytes(cipherData[start : start+p115RSABlockSize])
		p := new(big.Int).Exp(c, e, n)
		raw := p.Bytes()
		sepIdx := -1
		for i, b := range raw {
			if b == 0x00 {
				sepIdx = i
				break
			}
		}
		if sepIdx < 0 || sepIdx+1 > len(raw) {
			return nil, errors.New("cloud115: RSA 块缺少 PKCS#1 分隔符")
		}
		out = append(out, raw[sepIdx+1:]...)
	}
	return out, nil
}

// EncryptChromeDownURLPayload 使用 115 proapi /app/chrome/downurl 算法加密请求载荷并 Base64 编码。
func EncryptChromeDownURLPayload(plain []byte) string {
	return encryptChromePayloadWithKey(plain, p115PubN, p115PubE)
}

func encryptChromePayloadWithKey(plain []byte, n, e *big.Int) string {
	tmp := p115Reverse(p115XOR(plain, p115RSAKey))
	xorData := make([]byte, 16+len(tmp))
	copy(xorData[16:], p115XOR(tmp, p115GKeyL))
	return base64.StdEncoding.EncodeToString(p115RSAEncryptBlocks(xorData, n, e))
}

// DecryptChromeDownURLPayload 解密 115 proapi /app/chrome/downurl 返回的 Base64 data 字段。
func DecryptChromeDownURLPayload(cipherB64 string) ([]byte, error) {
	return decryptChromePayloadWithKey(cipherB64, p115PubN, p115PubE)
}

func decryptChromePayloadWithKey(cipherB64 string, n, e *big.Int) ([]byte, error) {
	rawCipher, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return nil, fmt.Errorf("cloud115: Base64 解码失败: %w", err)
	}
	plainBlocks, err := p115RSADecryptBlocks(rawCipher, n, e)
	if err != nil {
		return nil, err
	}
	if len(plainBlocks) < 16 {
		return nil, fmt.Errorf("cloud115: 解密数据长度过短 %d", len(plainBlocks))
	}
	keyL := p115RSAGenKey(plainBlocks[:16], 12)
	tmp := p115Reverse(p115XOR(plainBlocks[16:], keyL))
	return p115XOR(tmp, p115RSAKey), nil
}
