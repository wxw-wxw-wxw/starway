package password

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argon2Memory      uint32 = 19 * 1024
	argon2Iterations  uint32 = 2
	argon2Parallelism uint8  = 1

	argon2SaltLength = 16

	argon2KeyLength uint32 = 32
)

// ErrInvalidHash 表示数据库中的密码哈希格式无效或不受当前实现支持。
var ErrInvalidHash = errors.New("invalid password hash")

// Argon2Hasher 使用 Argon2id 实现密码哈希与验证。
type Argon2Hasher struct{}

// NewArgon2Hasher 创建 Argon2id 密码哈希器。
func NewArgon2Hasher() *Argon2Hasher {
	return &Argon2Hasher{}
}

// Hash 将明文密码转换成可存储的 Argon2id 编码字符串。
func (h *Argon2Hasher) Hash(
	password string,
) (string, error) {

	salt := make(
		[]byte,
		argon2SaltLength,
	)

	if _, err := rand.Read(
		salt,
	); err != nil {

		return "",
			fmt.Errorf(
				"generate password salt: %w",
				err,
			)
	}

	hash := argon2.IDKey(
		[]byte(password),
		salt,
		argon2Iterations,
		argon2Memory,
		argon2Parallelism,
		argon2KeyLength,
	)

	encodedSalt := base64.RawStdEncoding.EncodeToString(
		salt,
	)

	encodedHash := base64.RawStdEncoding.EncodeToString(
		hash,
	)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argon2Memory,
		argon2Iterations,
		argon2Parallelism,
		encodedSalt,
		encodedHash,
	), nil
}

// Verify 验证明文密码是否与已存储的 Argon2id 哈希匹配。
func (h *Argon2Hasher) Verify(
	password string,
	encodedHash string,
) (bool, error) {

	parts := strings.Split(
		encodedHash,
		"$",
	)

	if len(parts) != 6 ||
		parts[0] != "" ||
		parts[1] != "argon2id" {

		return false, ErrInvalidHash
	}

	expectedVersion := fmt.Sprintf(
		"v=%d",
		argon2.Version,
	)

	if parts[2] != expectedVersion {
		return false, ErrInvalidHash
	}

	expectedParameters := fmt.Sprintf(
		"m=%d,t=%d,p=%d",
		argon2Memory,
		argon2Iterations,
		argon2Parallelism,
	)

	if parts[3] != expectedParameters {
		return false, ErrInvalidHash
	}

	salt, err := base64.RawStdEncoding.DecodeString(
		parts[4],
	)

	if err != nil ||
		len(salt) != argon2SaltLength {

		return false, ErrInvalidHash
	}

	expectedHash, err := base64.RawStdEncoding.DecodeString(
		parts[5],
	)

	if err != nil ||
		len(expectedHash) != int(argon2KeyLength) {

		return false, ErrInvalidHash
	}

	actualHash := argon2.IDKey(
		[]byte(password),
		salt,
		argon2Iterations,
		argon2Memory,
		argon2Parallelism,
		argon2KeyLength,
	)

	return subtle.ConstantTimeCompare(
		actualHash,
		expectedHash,
	) == 1, nil
}
