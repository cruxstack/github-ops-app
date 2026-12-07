package policy

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// sshKey describes a public SSH key.
type sshKey struct {
	// Type is one of the domain key types, or the key's own type name when
	// it is none of them.
	Type string
	// Bits is the key's size, for key types with sizes.
	Bits int
	// Fingerprint is the key's SHA256 fingerprint, as ssh-keygen -l and
	// GitHub show it.
	Fingerprint string
}

// keyTypesByName maps SSH key type names to the domain key types and
// sizes of the types whose size the name fixes.
var keyTypesByName = map[string]struct {
	keyType string
	bits    int
}{
	"ssh-ed25519":                        {domain.KeyTypeEd25519, 256},
	"sk-ssh-ed25519@openssh.com":         {domain.KeyTypeEd25519SK, 256},
	"ecdsa-sha2-nistp256":                {domain.KeyTypeECDSA, 256},
	"ecdsa-sha2-nistp384":                {domain.KeyTypeECDSA, 384},
	"ecdsa-sha2-nistp521":                {domain.KeyTypeECDSA, 521},
	"sk-ecdsa-sha2-nistp256@openssh.com": {domain.KeyTypeECDSASK, 256},
}

// parseSSHKey reads a public key in authorized_keys form, such as
// "ssh-ed25519 AAAA... comment". The type is read from the encoded key,
// not the text before it.
func parseSSHKey(authorized string) (sshKey, error) {
	fields := strings.Fields(authorized)
	if len(fields) < 2 {
		return sshKey{}, errors.New("not a public key in authorized_keys form")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		if blob, err = base64.RawStdEncoding.DecodeString(fields[1]); err != nil {
			return sshKey{}, fmt.Errorf("invalid key encoding: %w", err)
		}
	}
	sum := sha256.Sum256(blob)
	key := sshKey{Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])}

	r := wireReader{b: blob}
	name := string(r.next())
	if r.err != nil || name == "" {
		return sshKey{}, errors.New("invalid key: no key type")
	}
	if known, ok := keyTypesByName[name]; ok {
		key.Type, key.Bits = known.keyType, known.bits
		return key, nil
	}
	switch name {
	case "ssh-rsa":
		// e, then the modulus n, whose length is the key's size
		r.next()
		key.Type, key.Bits = domain.KeyTypeRSA, bitLen(r.next())
	case "ssh-dss":
		// p, whose length is the key's size
		key.Type, key.Bits = domain.KeyTypeDSA, bitLen(r.next())
	default:
		key.Type = name
		return key, nil
	}
	if r.err != nil || key.Bits == 0 {
		return sshKey{}, fmt.Errorf("invalid %s key", name)
	}
	return key, nil
}

// bitLen returns the length in bits of a big-endian unsigned integer.
func bitLen(b []byte) int {
	return new(big.Int).SetBytes(b).BitLen()
}

// wireReader reads the length-prefixed fields of an SSH public key.
type wireReader struct {
	b   []byte
	err error
}

// next returns the next field, or nil once the key is exhausted or
// malformed.
func (r *wireReader) next() []byte {
	if r.err != nil {
		return nil
	}
	if len(r.b) < 4 {
		r.err = errors.New("truncated key")
		return nil
	}
	n := binary.BigEndian.Uint32(r.b)
	if uint64(n) > uint64(len(r.b)-4) {
		r.err = errors.New("truncated key")
		return nil
	}
	field := r.b[4 : 4+n]
	r.b = r.b[4+n:]
	return field
}
