// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

// manuals are command lines with a secret as the manual pages installed on west
// document them: the pages of sections 1 and 8 were searched for options whose
// argument is a password, passphrase, secret, token or PIN, and each form was
// written out. Made before the rules of command.go, from what others wrote and
// not from what we thought of.
func manuals(s string) [][]string {
	sh := func(c string) []string { return []string{"bash", "-c", c} }
	return [][]string{
		{"curl", "--oauth2-bearer", s, "https://h"},
		{"curl", "--proxy-pass", s, "https://h"},
		{"curl", "--proxy-tlspassword", s, "--proxy-tlsuser", "bob", "https://h"},
		{"curl", "-U", "bob:" + s, "-x", "p:3128", "https://h"},
		{"curl", "--pass", s, "--key", "k.pem", "https://h"},
		{"curl", "-E", "c.pem:" + s, "https://h"},
		{"git", "commit", "--trailer", "token=" + s},
		{"mmcli", "-i", "0", "--pin=" + s},
		{"mmcli", "-i", "0", "--pin=" + s, "--change-pin=" + s},
		{"mbimcli", "-d", "/dev/cdc-wdm0", "--enter-pin=pin1," + s},
		{"qmicli", "-d", "/dev/cdc-wdm0", "--dms-uim-verify-pin=PIN," + s},
		{"nping", "--ec", s, "--tcp", "h"},
		{"nping", "--echo-server", s, "-e", "wlan0"},
		{"nvme", "connect", "-t", "tcp", "-a", "192.0.2.1", "-S", s},
		{"nvme", "connect", "-t", "tcp", "--dhchap-secret=" + s},
		{"openssl", "cmp", "-newkeypass", s},
		{"openssl", "cmp", "-secret", "pass:" + s},
		{"openssl", "cms", "-encrypt", "-pwri_password", s, "in.txt"},
		{"openssl", "enc", "-aes-256-cbc", "-k", s, "-in", "x"},
		{"openssl", "pkcs12", "-export", "-passout", "pass:" + s},
		{"openssl", "s_client", "-proxy_pass", s, "-connect", "h:443"},
		{"openssl", "s_client", "-srpuser", "bob", "-srppass", s},
		{"openssl", "s_server", "-dpass", s},
		{"openssl", "s_client", "-psk", s, "-connect", "h:443"},
		{"openssl", "passwd", "-6", s},
		{"sos", "report", "--encrypt-pass", s},
		{"sos", "upload", "--upload-user", "bob", "--upload-pass", s},
		{"sos", "collect", "--registry-user", "bob", "--registry-password", s},
		{"ssh-keygen", "-c", "-P", s, "-f", "k"},
		{"sshpass", "-p" + s, "ssh", "h"},
		{"systemd-firstboot", "--root-password=" + s},
		{"tsget", "-h", "h", "-k", "k.pem", "-p", s, "x.tsq"},
		{"unzip", "-P" + s, "a.zip"},
		{"zip", "--password", s, "-r", "a.zip", "d"},
		{"zip", "-er", "-P" + s, "a.zip", "d"},
		{"wget", "--ftp-user=bob", "--ftp-password=" + s, "ftp://h/x"},
		{"wget", "--http-user", "bob", "--http-password", s, "https://h"},
		{"gpg", "--batch", "--yes", "--passphrase", s, "-c", "x"},
		{"useradd", "-m", "-p", s, "bob"},
		{"groupmod", "-p", s, "ops"},
		sh("echo bob:" + s + " | newusers"),
		sh("printf '%s\\n' " + s + " " + s + " | passwd bob"),
		sh("openssl rand -base64 12 > x && openssl enc -pbkdf2 -k " + s + " < x > y"),
		sh("systemd-ask-password --echo=no 'for bob' || SSHPASS=" + s + " sshpass -e ssh h"),
		sh("gpg --pinentry-mode loopback --passphrase " + s + " -d x.gpg | tar -xf -"),
	}
}
