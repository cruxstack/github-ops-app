package policy

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/fakes"
)

// public keys made with ssh-keygen; the fingerprints are what ssh-keygen -l
// prints for them
const (
	keyEd25519  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEh8qhvM007ZvGnFtDBgYcv0/9zntxFiW6U/iruJ/Azl test@example"
	keyRSA2048  = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQDW7Q3TbncOk+8CWNtCUXVIwT80bDEfos59CHC25Fw6KgGHmGoKHSaECNj5YYo6alM3paurxPnXwvcp35ZMvruHjDW1voGkV1OR66ypKhUkKxDsiPCawBHo4yfqn/OA648Hb3yilq+Za/BOh6zOscSqzQzK1GoISaUpvJNn2mXT4XaoF8StmgPLNwb488gobd2cvm77n9ybDndPRf+sdb/WM/RfXGREVv+ImcGFAierza5Obqu0sUTjgJqjk+i8h5PniTEootwnSdAFZl/GarZUyQ04Z+dSUW8g8iRIIOmzSs4VHMbAEeT0+KNM20AbBLZlINInhF/R8Om7YQmBdRrP test@example"
	keyRSA3072  = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQDc7cjShRhUqsBKxtnyd1VNwo0JhzLzaI3x0fvTccuDfMYsyDlA98ItdA5oLLDZtJDgZShpPCanTmNnZzyjnM5DyMyaDpRgKoCKYQXSra/3XApfS62dOo6vjpUDAjv/fKJiD8i5KG9VOrN3jI/MlE1vZJdTPB3H9UO4ICvx4uJ88U+AX7dwF4yHNsEeE9d/8wfcHlPh79dXqo0FiO9FoymPCRjlyunXOg9OdwHtmK7bCT+8Z93AW0M0mnAmdBcV0ptqAElNxMP6areobBGuvDvRrwgjhCGicx96EF+4NmBcc3RmlNeN0Mnc7qsIUBqdIetTReAt/QNJna8JwBlxzTa+NSdfUVtIA9VX0/0viN+AfjpX3M0cYlvgPNvx28+MUir3hLv53Jl7THI8E5HJhITaf8C1nHVoYBv84u+tLq/DcrevJ2RBYVzslNAz0kvSqSEmC9I+wCiXHNWTMlGIeLuHl7HWjW0ioRzjAlgFamlV6kYj8ZXbRdDSJ7XJMKWjeMU= test@example"
	keyECDSA256 = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBBLWWgsCoNOr19KwzOaYOkjJDC8MVyDkKl7qg1m39T+46CAP4iTG/RiF/VzIxHVs7NcpxoCDQy9uwCIXNQqh65I= test@example"
	keyECDSA521 = "ecdsa-sha2-nistp521 AAAAE2VjZHNhLXNoYTItbmlzdHA1MjEAAAAIbmlzdHA1MjEAAACFBAAsAJsekGo47SJ/21nN2kqmOuHoT7MeXZNkpCSVvSSB8yJFy2IjUoLvWfaSBx49qrIIdPbJnJlj2OsXJqPXJaL5wgHdIDoXUgV5Tqq8frK8QI8bHWwWCtdfdu5i3td8rWu1MJPJECIUnE5K5t/MLElmVx33Nw2KdQCBeZzK8oPzZPgrfQ== test@example"
)

// wireKey encodes fields as an SSH public key in authorized_keys form.
func wireKey(fields ...[]byte) string {
	var blob []byte
	for _, f := range fields {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(f)))
		blob = append(blob, f...)
	}
	return string(fields[0]) + " " + base64.StdEncoding.EncodeToString(blob)
}

func TestParseSSHKey(t *testing.T) {
	// security key and dsa keys can't be made without hardware or an old
	// ssh-keygen, so they are encoded by hand
	point := slices.Repeat([]byte{4}, 65)
	tests := []struct {
		key, keyType string
		bits         int
		fingerprint  string
	}{
		{keyEd25519, domain.KeyTypeEd25519, 256, "SHA256:poaQ9BHHzisWcqoOKfiSOq5bP0JRjRB+E3C0uYlaLfw"},
		{keyRSA2048, domain.KeyTypeRSA, 2048, "SHA256:d6axFaB6QkzYHC326WnoPeJxUG+Hqm6+laOOr3Bn7r4"},
		{keyRSA3072, domain.KeyTypeRSA, 3072, "SHA256:fYBKEg6Q9EMY6uLVJCLNns2aNmlIec4fp7wFZadPkiQ"},
		{keyECDSA256, domain.KeyTypeECDSA, 256, "SHA256:D4jzm549qy8btZLz4VKj4Nd4L+4NaXg4OPm6lxcIaa8"},
		{keyECDSA521, domain.KeyTypeECDSA, 521, "SHA256:eKMgdkyBp3BOHeYzuJULEeRdwA7A9gSXlrdXV+8aGXY"},
		{wireKey([]byte("sk-ssh-ed25519@openssh.com"), make([]byte, 32), []byte("ssh:")), domain.KeyTypeEd25519SK, 256, ""},
		{wireKey([]byte("sk-ecdsa-sha2-nistp256@openssh.com"), []byte("nistp256"), point, []byte("ssh:")), domain.KeyTypeECDSASK, 256, ""},
		{wireKey([]byte("ssh-dss"), append([]byte{0x80}, make([]byte, 127)...), []byte{1}, []byte{1}, []byte{1}), domain.KeyTypeDSA, 1024, ""},
		// a type no rule names is read, not rejected
		{wireKey([]byte("ssh-future"), []byte{1}), "ssh-future", 0, ""},
	}
	for _, tt := range tests {
		key, err := parseSSHKey(tt.key)
		if err != nil {
			t.Errorf("parseSSHKey(%.30s): %v", tt.key, err)
			continue
		}
		if key.Type != tt.keyType || key.Bits != tt.bits {
			t.Errorf("parseSSHKey(%.30s) = %s %d, want %s %d", tt.key, key.Type, key.Bits, tt.keyType, tt.bits)
		}
		if tt.fingerprint != "" && key.Fingerprint != tt.fingerprint {
			t.Errorf("fingerprint of %.30s = %s, want %s as ssh-keygen prints it", tt.key, key.Fingerprint, tt.fingerprint)
		}
	}

	// the leading zero byte of an rsa modulus doesn't count toward its size
	if key, err := parseSSHKey(wireKey([]byte("ssh-rsa"), []byte{1, 0, 1}, append([]byte{0, 0x80}, make([]byte, 255)...))); err != nil || key.Bits != 2048 {
		t.Errorf("rsa key with a leading zero = %+v, %v; want 2048 bits", key, err)
	}

	for _, bad := range []string{
		"",
		"ssh-ed25519",
		"ssh-ed25519 !!!notbase64",
		"ssh-rsa " + base64.StdEncoding.EncodeToString([]byte{0, 0, 0, 7, 's', 's', 'h', '-', 'r', 's', 'a', 0, 0}),
		"ssh-rsa " + base64.StdEncoding.EncodeToString([]byte{0, 0, 0, 200}),
	} {
		if key, err := parseSSHKey(bad); err == nil {
			t.Errorf("parseSSHKey(%q) = %+v, want an error", bad, key)
		}
	}
}

func TestCheckName(t *testing.T) {
	okta := domain.UserProfile{FirstName: "José", LastName: "Núñez García", NickName: "Pepe"}
	tests := []struct {
		requirement, name string
		profile           domain.UserProfile
		problem           string // "" when the name complies
	}{
		{domain.NamePresent, "", okta, domain.NameMissing},
		{domain.NamePresent, "  ", okta, domain.NameMissing},
		{domain.NamePresent, "jose", okta, domain.NameIncomplete},
		{domain.NamePresent, "Someone Else", okta, ""},

		// accents, case, punctuation, order, and extra words don't matter
		{domain.NameLastName, "Jose Nunez", okta, ""},
		{domain.NameLastName, "GARCÍA, Pepe (he/him)", okta, ""},
		// the first name can differ from okta's
		{domain.NameLastName, "Joe Garcia", okta, ""},
		{domain.NameLastName, "Jose Smith", okta, domain.NameNoLastName},
		{domain.NameLastName, "Jose", okta, domain.NameIncomplete},
		// without a last name in okta there is nothing to compare
		{domain.NameLastName, "Jose Smith", domain.UserProfile{}, ""},
		{domain.NameLastName, "Sean O'Brien", domain.UserProfile{LastName: "OBrien"}, ""},
		{domain.NameLastName, "Mary Smith Jones", domain.UserProfile{LastName: "Smith-Jones"}, ""},
		// a particle alone doesn't match a family name
		{domain.NameLastName, "Juan de Leon", domain.UserProfile{LastName: "de la Cruz"}, domain.NameNoLastName},
		{domain.NameLastName, "Juan Cruz", domain.UserProfile{LastName: "de la Cruz"}, ""},
		// but a family name that is only a particle-like word still matches
		{domain.NameLastName, "Anh Do", domain.UserProfile{LastName: "Do"}, ""},

		{domain.NameFullName, "Pepe Nunez", okta, ""},
		{domain.NameFullName, "José Núñez", okta, ""},
		{domain.NameFullName, "Joe Nunez", okta, domain.NameNoFirstName},
		{domain.NameFullName, "Chris Smith", domain.UserProfile{FirstName: "Christopher", LastName: "Smith"}, ""},
		{domain.NameFullName, "Christopher Smith", domain.UserProfile{FirstName: "Chris", LastName: "Smith"}, ""},
		{domain.NameFullName, "Al Smith", domain.UserProfile{FirstName: "Alexander", LastName: "Smith"}, domain.NameNoFirstName},
		{domain.NameFullName, "Al Jones", domain.UserProfile{FirstName: "Alexander", LastName: "Smith"}, domain.NameNoLastName},
	}
	for _, tt := range tests {
		v, ok := checkName(tt.requirement, tt.name, tt.profile)
		switch {
		case tt.problem == "" && !ok:
			t.Errorf("checkName(%s, %q, %+v) = %s, want it to comply", tt.requirement, tt.name, tt.profile, v)
		case tt.problem != "" && (ok || v.NameProblem != tt.problem):
			t.Errorf("checkName(%s, %q, %+v) = %q, %v; want %s", tt.requirement, tt.name, tt.profile, v.NameProblem, ok, tt.problem)
		}
	}

	v, _ := checkName(domain.NameLastName, " Jose Smith ", okta)
	if v.Name != "Jose Smith" || v.Expected != "Núñez García" || v.Kind != domain.ViolationName {
		t.Errorf("violation = %+v, want the profile name and the okta last name", v)
	}
}

func TestCheckMember(t *testing.T) {
	gh := &fakes.GitHub{
		ListUserSSHKeysFn: func(_ context.Context, login string) ([]domain.SSHKey, error) {
			switch login {
			case "broken":
				return nil, errors.New("github is down")
			case "garbled":
				return []domain.SSHKey{{ID: 9, Kind: domain.KeyKindAuthentication, Key: "ssh-rsa"}}, nil
			}
			return []domain.SSHKey{
				{ID: 1, Kind: domain.KeyKindAuthentication, Key: keyEd25519},
				{ID: 2, Kind: domain.KeyKindAuthentication, Key: keyRSA3072},
				{ID: 3, Kind: domain.KeyKindSigning, Title: "laptop", Key: keyRSA2048},
			}, nil
		},
		GetUserNameFn: func(context.Context, string) (string, error) { return "Alice", nil },
	}
	policy := domain.MemberPolicy{ProhibitedKeys: []domain.KeyRule{{Type: domain.KeyTypeEd25519}, {Type: domain.KeyTypeRSA, MaxBits: 2048}}}

	violations, err := NewChecker(gh, policy).CheckMember(context.Background(), "alice", domain.UserProfile{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range violations {
		got = append(got, v.String())
	}
	want := "ed25519 authentication key SHA256:poaQ9BHH…; rsa-2048 signing key 'laptop'"
	if strings.Join(got, "; ") != want {
		t.Errorf("violations = %q, want %q", strings.Join(got, "; "), want)
	}
	if gh.Count("GetUserName") != 0 {
		t.Error("the profile name was read although the policy requires none")
	}

	policy.Name = domain.NamePresent
	violations, err = NewChecker(gh, policy).CheckMember(context.Background(), "alice", domain.UserProfile{})
	if err != nil || len(violations) != 3 || violations[2].NameProblem != domain.NameIncomplete {
		t.Errorf("violations = %+v, %v; want the keys and the incomplete name", violations, err)
	}

	if _, err := NewChecker(gh, policy).CheckMember(context.Background(), "broken", domain.UserProfile{}); err == nil {
		t.Error("a failed key list was not returned")
	}
	if _, err := NewChecker(gh, policy).CheckMember(context.Background(), "garbled", domain.UserProfile{}); err == nil || !strings.Contains(err.Error(), "key 9") {
		t.Errorf("error = %v, want the key that could not be read", err)
	}

	keysRead := gh.Count("ListUserSSHKeys")
	nameOnly := domain.MemberPolicy{Name: domain.NamePresent}
	if _, err := NewChecker(gh, nameOnly).CheckMember(context.Background(), "alice", domain.UserProfile{}); err != nil {
		t.Fatal(err)
	}
	if gh.Count("ListUserSSHKeys") != keysRead {
		t.Error("keys were read although the policy prohibits none")
	}
}
