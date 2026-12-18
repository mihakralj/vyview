package ookla

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
)

// STATIC: recovered native-aes-ctr-ivmask-v1 mask. This is public
// interoperability material, not a confidential application key.
var nativeKeyMask = [32]byte{
	0xff, 0x59, 0x9c, 0xb5, 0x04, 0x87, 0x5f, 0x6a,
	0x6a, 0x75, 0xee, 0xd2, 0x9e, 0x64, 0x69, 0x71,
	0x69, 0x7d, 0xed, 0xf7, 0x13, 0x69, 0xe0, 0x06,
	0x02, 0x67, 0x60, 0xa4, 0x42, 0x6b, 0x95, 0xc6,
}

type commandMode uint8

const (
	modeAES commandMode = iota
	modePlaintext
	modeLegacy
)

func (m commandMode) String() string {
	switch m {
	case modeAES:
		return "aes-256-ctr"
	case modeLegacy:
		return "legacy-rotation"
	default:
		return "plaintext"
	}
}

// commandCodec owns mode detection and the cached key for exactly one native
// control connection. It is not safe for concurrent use; a connection's state
// owner is the only caller.
type commandCodec struct {
	mode       commandMode
	aesPresent bool
	detected   bool
	legacy     byte
	key        [32]byte
	keySet     bool
	block      cipher.Block
	random     io.Reader
}

func newCommandCodec() *commandCodec {
	return &commandCodec{mode: modeAES, aesPresent: true, random: rand.Reader}
}

func deriveNativeKey(iv []byte) ([32]byte, error) {
	var key [32]byte
	if len(iv) != 16 {
		return key, fmt.Errorf("native IV must be 16 bytes, got %d", len(iv))
	}
	for i := range key {
		key[i] = iv[i%16] ^ nativeKeyMask[i]
	}
	return key, nil
}

func (c *commandCodec) setKeyFromIV(iv []byte) error {
	if c.keySet {
		return nil
	}
	key, err := deriveNativeKey(iv)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return fmt.Errorf("initialize native AES-256: %w", err)
	}
	c.key = key
	c.block = block
	c.keySet = true
	return nil
}

func (c *commandCodec) ctr(data, iv []byte) ([]byte, error) {
	if len(iv) != aes.BlockSize {
		return nil, fmt.Errorf("native IV must be %d bytes", aes.BlockSize)
	}
	if err := c.setKeyFromIV(iv); err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	// Each frame has its own IV and therefore a fresh CTR stream. cipher.NewCTR
	// implements the recovered big-endian counter increment and partial blocks.
	cipher.NewCTR(c.block, iv).XORKeyStream(out, data)
	return out, nil
}

func isEscapedByte(b byte) bool {
	switch b {
	case 0x00, 0x0a, 0x0d, 0x16, 0xef:
		return true
	default:
		return false
	}
}

func escapeNativeFrame(input []byte) []byte {
	out := make([]byte, 0, len(input)+1)
	for _, b := range input {
		if isEscapedByte(b) {
			out = append(out, 0xef, b+1)
		} else {
			out = append(out, b)
		}
	}
	return append(out, '\n')
}

func unescapeNativeFrame(frame []byte) ([]byte, error) {
	if len(frame) == 0 || frame[len(frame)-1] != '\n' {
		return nil, errors.New("native AES frame is missing its outer LF")
	}
	frame = frame[:len(frame)-1]
	out := make([]byte, 0, len(frame))
	for i := 0; i < len(frame); i++ {
		if frame[i] != 0xef {
			out = append(out, frame[i])
			continue
		}
		if i+1 == len(frame) {
			return nil, errors.New("native AES frame has a trailing lone escape")
		}
		i++
		out = append(out, frame[i]-1) //nolint:gosec // G602: i+1 < len(frame) verified above
	}
	return out, nil
}

func rotateLetters(input []byte, shift int) []byte {
	out := make([]byte, len(input))
	shift = ((shift % 26) + 26) % 26
	for i, b := range input {
		switch {
		case b >= 'a' && b <= 'z':
			out[i] = 'a' + byte((int(b-'a')+shift)%26)
		case b >= 'A' && b <= 'Z':
			out[i] = 'A' + byte((int(b-'A')+shift)%26)
		default:
			out[i] = b
		}
	}
	return out
}

func sequentialUpperPair(a, b byte) bool {
	return a >= 'A' && a <= 'Z' && (b == a+1 || (a == 'Z' && b == 'A'))
}

func plaintextHeuristic(input []byte) bool {
	for _, b := range input {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == ' ' || b == '-' || b == '.' || b == '_' {
			continue
		}
		return false
	}
	return true
}

// detect applies the STATIC first-input heuristic. AES without an AES object is
// deliberately retryable, matching the recovered initialization behavior.
func (c *commandCodec) detect(input []byte) {
	c.mode = modePlaintext
	c.legacy = 0
	trimmed := bytes.TrimSuffix(input, []byte{'\n'})
	if len(trimmed) >= 3 && trimmed[2] == ' ' && sequentialUpperPair(trimmed[0], trimmed[1]) {
		c.mode = modeLegacy
		c.legacy = byte((int(trimmed[0]) - 46) % 26) //nolint:gosec // G115: trimmed[0] is 'A'..'Z' (65..90), result is 0..25
		c.detected = true
		return
	}
	if len(trimmed) < 16 || plaintextHeuristic(trimmed) {
		c.detected = true
		return
	}
	if c.aesPresent {
		c.mode = modeAES
		c.detected = true
		return
	}
	c.mode = modeAES
	c.detected = false
}

func (c *commandCodec) downgrade() error {
	switch c.mode {
	case modeAES:
		c.mode = modePlaintext
		c.detected = true
		return nil
	case modeLegacy:
		c.mode = modePlaintext
		c.legacy = 0
		c.detected = true
		return nil
	default:
		return errors.New("plaintext native command channel cannot downgrade further")
	}
}

func normalizeCommand(command []byte) []byte {
	out := bytes.Clone(command)
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	return out
}

func (c *commandCodec) encode(command []byte) ([]byte, error) {
	if c.mode != modeAES {
		command = normalizeCommand(command)
		if c.mode == modeLegacy {
			return rotateLetters(command, int(c.legacy)), nil
		}
		return command, nil
	}
	if !c.aesPresent {
		return nil, errors.New("native AES mode requested without AES support")
	}
	if len(command) > maxCommandFrame {
		return nil, errors.New("native command exceeds local limit")
	}
	iv := make([]byte, 16)
	if _, err := io.ReadFull(c.random, iv); err != nil {
		return nil, fmt.Errorf("generate native IV: %w", err)
	}
	var lengthByte [1]byte
	if _, err := io.ReadFull(c.random, lengthByte[:]); err != nil {
		return nil, fmt.Errorf("select native suffix length: %w", err)
	}
	n := int(lengthByte[0] % 21)
	var suffix []byte
	if n > 0 {
		suffix = make([]byte, n)
		if _, err := io.ReadFull(c.random, suffix); err != nil {
			return nil, fmt.Errorf("generate native suffix: %w", err)
		}
	}
	return c.encodeFrame(command, iv, suffix)
}

// encodeFrame is deterministic when iv and suffix are supplied. A zero-length
// suffix omits both the marker and suffix, as in the recovered native branch.
func (c *commandCodec) encodeFrame(command, iv, suffix []byte) ([]byte, error) {
	if c.mode != modeAES {
		return c.encode(command)
	}
	if len(suffix) > 20 {
		return nil, errors.New("native suffix exceeds 20 bytes")
	}
	plain := bytes.Clone(command)
	if len(plain) > 0 && plain[len(plain)-1] == '\n' {
		plain = plain[:len(plain)-1]
	}
	if len(suffix) > 0 {
		plain = append(plain, 0xef)
		plain = append(plain, suffix...)
	}
	if len(plain) > maxCommandFrame {
		return nil, errors.New("native plaintext command exceeds local limit")
	}
	ciphertext, err := c.ctr(plain, iv)
	if err != nil {
		return nil, err
	}
	unescaped := make([]byte, 0, 16+len(ciphertext))
	unescaped = append(unescaped, iv...)
	unescaped = append(unescaped, ciphertext...)
	wire := escapeNativeFrame(unescaped)
	if len(wire) > maxCommandFrame {
		return nil, errors.New("native encoded frame exceeds local limit")
	}
	return wire, nil
}

func (c *commandCodec) decode(frame []byte) ([]byte, error) {
	if !c.detected {
		c.detect(frame)
	}
	switch c.mode {
	case modePlaintext:
		return bytes.Clone(frame), nil
	case modeLegacy:
		return rotateLetters(frame, 26-int(c.legacy)), nil
	case modeAES:
		if !c.aesPresent {
			return nil, errors.New("native AES input requires AES support")
		}
		if len(frame) > maxCommandFrame {
			return nil, errors.New("native encoded frame exceeds local limit")
		}
		unescaped, err := unescapeNativeFrame(frame)
		if err != nil {
			return nil, err
		}
		if len(unescaped) < 16 {
			return nil, fmt.Errorf("native AES frame has short IV: %d bytes", len(unescaped))
		}
		plain, err := c.ctr(unescaped[16:], unescaped[:16])
		if err != nil {
			return nil, err
		}
		if i := bytes.IndexByte(plain, 0xef); i >= 0 {
			plain = plain[:i]
		}
		if len(plain) > maxCommandFrame {
			return nil, errors.New("native plaintext command exceeds local limit")
		}
		return plain, nil
	default:
		return nil, errors.New("unknown native command mode")
	}
}
