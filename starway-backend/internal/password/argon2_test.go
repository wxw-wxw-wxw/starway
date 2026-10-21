package password

import (
	"errors"
	"testing"
)

// TestArgon2Hasher_HashAndVerify 验证密码可以正确哈希和验证。
func TestArgon2Hasher_HashAndVerify(
	t *testing.T,
) {

	hasher := NewArgon2Hasher()

	encodedHash, err := hasher.Hash(
		"plain_password",
	)

	if err != nil {
		t.Fatal(err)
	}

	if encodedHash == "plain_password" {
		t.Fatal(
			"expected encoded hash to differ from plain password",
		)
	}

	ok, err := hasher.Verify(
		"plain_password",
		encodedHash,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !ok {
		t.Fatal(
			"expected correct password to verify",
		)
	}

	ok, err = hasher.Verify(
		"wrong_password",
		encodedHash,
	)

	if err != nil {
		t.Fatal(err)
	}

	if ok {
		t.Fatal(
			"expected wrong password to fail verification",
		)
	}
}

// TestArgon2Hasher_UsesRandomSalt 验证相同密码每次都会得到不同的哈希字符串。
func TestArgon2Hasher_UsesRandomSalt(
	t *testing.T,
) {

	hasher := NewArgon2Hasher()

	firstHash, err := hasher.Hash(
		"same_password",
	)

	if err != nil {
		t.Fatal(err)
	}

	secondHash, err := hasher.Hash(
		"same_password",
	)

	if err != nil {
		t.Fatal(err)
	}

	if firstHash == secondHash {
		t.Fatal(
			"expected different hashes for the same password",
		)
	}
}

// TestArgon2Hasher_Verify_InvalidHash 验证非法哈希格式会返回明确错误。
func TestArgon2Hasher_Verify_InvalidHash(
	t *testing.T,
) {

	hasher := NewArgon2Hasher()

	_, err := hasher.Verify(
		"plain_password",
		"not-a-valid-hash",
	)

	if !errors.Is(
		err,
		ErrInvalidHash,
	) {

		t.Fatalf(
			"expected ErrInvalidHash, got %v",
			err,
		)
	}
}
