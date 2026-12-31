package main

// The sign-ins are kept in the Mac's login keychain through /usr/bin/security. The secret
// goes to it on standard input, never on a command line other processes can read.

import (
	"errors"
	"os/exec"
	"strings"
)

var securityTool = "/usr/bin/security"

// plain reports whether s can be written inside quotes in a `security -i` command.
func plain(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\"\\\r\n\x00")
}

func storeCredential(email, credential string) error {
	if !plain(email) || !plain(credential) {
		return errors.New("unexpected characters in the sign-in")
	}
	cmd := exec.Command(securityTool, "-i")
	cmd.Stdin = strings.NewReader(`add-generic-password -U -s "` + keychainService + `" -a "` + email + `" -w "` + credential + "\"\n")
	if err := cmd.Run(); err != nil {
		return errors.New("the keychain did not save the sign-in")
	}
	if saved, err := loadCredential(email); err != nil || saved != credential {
		return errors.New("the keychain did not save the sign-in")
	}
	return nil
}

func loadCredential(email string) (string, error) {
	out, err := exec.Command(securityTool, "find-generic-password", "-s", keychainService, "-a", email, "-w").Output()
	if err != nil {
		return "", errors.New("no saved sign-in for " + email + "; sign in again")
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func deleteCredential(email string) {
	_ = exec.Command(securityTool, "delete-generic-password", "-s", keychainService, "-a", email).Run()
}
