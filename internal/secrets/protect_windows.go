// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Read, and list the folder.
const readAccess = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE

const dpapiFlags = windows.CRYPTPROTECT_LOCAL_MACHINE | windows.CRYPTPROTECT_UI_FORBIDDEN

// protect encrypts a value so that only this machine can read it. Any account on
// the machine could, which is why the file's permissions matter too.
func protect(name string, plain []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(plain), nil, boundToName(name), 0, nil, dpapiFlags, &out); err != nil {
		return nil, fmt.Errorf("encrypt with DPAPI: %w", err)
	}
	data := takeBlob(out)
	sum := sha256.Sum256(data)
	return append(sum[:], data...), nil
}

// unprotect reverses protect. DPAPI ignores changes to 16 bytes near the start
// of its data, which name the provider. The checksum in front catches those;
// DPAPI itself protects the value.
func unprotect(name string, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil // reported as empty
	}
	const problem = "can't decrypt: the file was changed, renamed or made on another machine"
	if len(data) <= sha256.Size || sha256.Sum256(data[sha256.Size:]) != [sha256.Size]byte(data[:sha256.Size]) {
		return nil, errors.New(problem)
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(data[sha256.Size:]), nil, boundToName(name), 0, nil, dpapiFlags, &out); err != nil {
		return nil, fmt.Errorf(problem+": %w", err)
	}
	return takeBlob(out), nil
}

// boundToName stops one secret's file from being passed off as another's.
func boundToName(name string) *windows.DataBlob {
	return blob([]byte("enrollwright secret " + name))
}

func blob(data []byte) *windows.DataBlob {
	return &windows.DataBlob{Size: uint32(len(data)), Data: unsafe.SliceData(data)}
}

// takeBlob copies and frees memory that Windows allocated.
func takeBlob(b windows.DataBlob) []byte {
	if b.Data == nil {
		return nil
	}
	data := append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return data
}

// makeFolder creates a folder for administrators and SYSTEM alone, and passes
// that on to the files in it. Someone who is not an administrator gets access
// too, or they could not use the folder they just made.
func makeFolder(path string) error {
	sddl := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	isAdmin, err := windows.Token(0).IsMember(admins)
	if err != nil {
		return err
	}
	if !isAdmin {
		self, err := currentUser()
		if err != nil {
			return err
		}
		sddl += "(A;OICI;FA;;;" + self.String() + ")"
	}
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes := &windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	if err := windows.CreateDirectory(name, attributes); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

func checkFolder(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the permissions of %s: %w", path, err)
	}
	return checkAccess(path, descriptor)
}

func checkFile(f *os.File) error {
	descriptor, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the permissions of %s: %w", f.Name(), err)
	}
	return checkAccess(f.Name(), descriptor)
}

// checkAccess allows SYSTEM, administrators, whoever is running this, and
// single accounts, which someone must have added on purpose. It refuses every
// other group, whatever access it has.
func checkAccess(path string, descriptor *windows.SECURITY_DESCRIPTOR) error {
	dacl, _, err := descriptor.DACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return fmt.Errorf("read the permissions of %s: %w", path, err)
	}
	if dacl == nil {
		return exposedTo(path, "everyone")
	}
	self, err := currentUser()
	if err != nil {
		return err
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("read the permissions of %s: %w", path, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return exposedTo(path, "a rule of a kind Enrollwright doesn't know")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
			sid.Equals(self) || singleAccount(sid) {
			continue
		}
		return exposedTo(path, accountName(sid))
	}
	return nil
}

func exposedTo(path, who string) error {
	return fmt.Errorf("%w: %s gives access to %s. Remove that access, and replace the credential if someone else could have read it",
		ErrExposed, path, who)
}

// singleAccount reports whether a SID is one user, managed service account or
// Windows service. It is false for groups, for accounts that many services
// share and for a SID that can't be looked up.
func singleAccount(sid *windows.SID) bool {
	const services, allServices = "S-1-5-80-", "S-1-5-80-0"
	if s := sid.String(); strings.HasPrefix(s, services) {
		return s != allServices
	}
	_, _, kind, err := sid.LookupAccount("")
	return err == nil && kind == windows.SidTypeUser
}

func accountName(sid *windows.SID) string {
	name, domain, _, err := sid.LookupAccount("")
	if err != nil {
		return sid.String()
	}
	return strings.TrimPrefix(domain+`\`+name, `\`)
}

func currentUser() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("find the current account: %w", err)
	}
	return user.User.Sid, nil
}

// grantRead adds read access to the folder. Windows passes it on to the files
// that are already there.
func grantRead(folder, account string) error {
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return fmt.Errorf("find the service account: %w", err)
	}
	if !singleAccount(sid) {
		return fmt.Errorf("%s is not a single account. Use a service account that only Enrollwright uses", accountName(sid))
	}
	descriptor, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the permissions of %s: %w", folder, err)
	}
	old, _, err := descriptor.DACL()
	if err != nil {
		return fmt.Errorf("read the permissions of %s: %w", folder, err)
	}
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: readAccess,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, old)
	if err != nil {
		return fmt.Errorf("give %s access: %w", account, err)
	}
	// Without this, the folder could start taking permissions from its parent.
	control, _, err := descriptor.Control()
	if err != nil {
		return fmt.Errorf("read the permissions of %s: %w", folder, err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("give %s access to %s: %w", account, folder, err)
	}
	return checkFolder(folder)
}
