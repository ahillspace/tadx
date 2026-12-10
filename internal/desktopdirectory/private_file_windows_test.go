package desktopdirectory

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestInstalledAuthorizationFilesHavePrivateACLs(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	if _, err := Install(t.Context(), state, repo, fixtureDesktopContact, true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	want, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(repo, "Extensions", manifestName), filepath.Join(state, markerName)} {
		got, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if got.String() != want.String() {
			t.Errorf("%s does not restrict access to the installing user and SYSTEM", filepath.Base(path))
		}
	}
}
