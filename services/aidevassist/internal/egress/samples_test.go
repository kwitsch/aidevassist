package egress

import "strings"

// liveToken has the shape of a GitHub token. It is assembled at run time so that no scanner flags
// this source file.
var liveToken = "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

// liveText is n bytes of plain lines without a blank line that hold token at offset at. A neutral
// "see " goes in front of the token, except at offset 0. An empty token gives a clean text.
func liveText(n, at int, token string) string {
	const line = "plain words that no rule of a scanner knows\n"

	fill := func(n int) string { return strings.Repeat(line, n/len(line)+1)[:n] }

	if token == "" {
		return fill(n)
	}

	head := ""
	if at > 0 {
		head = fill(at-len("see ")) + "see "
	}

	rest := n - at - len(token)
	if rest == 0 {
		return head + token
	}

	return head + token + "\n" + fill(rest-1)
}

// fakeKey is an armored private key block of n bytes without key material, on request with the blank
// line of a PGP block or an encrypted PEM block. Its ends are assembled at run time so that no
// scanner flags this source file.
func fakeKey(n int, blank bool) string {
	const line = "no key material, a filler line of the armored block for tests 0123\n"

	head, foot := "-----BEGIN PGP PRIVATE"+" KEY BLOCK-----\n", "-----END PGP PRIVATE"+" KEY BLOCK-----\n"
	if blank {
		head += "Version: none\n\n"
	}

	fill := n - len(head) - len(foot)

	return head + strings.Repeat(line, fill/len(line)+1)[:fill-1] + "\n" + foot
}
