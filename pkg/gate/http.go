package gate

// http.go reads curl, wget and the like. They may not reach GitHub, where they
// could merge with the token of gh. So the gate must see the host of a call that
// can carry a credential.

import (
	"regexp"
	"strings"
)

var (
	// urlToPath is a URL up to the slash after its host: what follows cannot
	// change the host.
	urlToPath = regexp.MustCompile(`^https?://([A-Za-z0-9.-]+|\[::1\])(:[0-9]+)?/`)
	// urlToPort is a URL of this machine up to its port.
	urlToPort = regexp.MustCompile(`^https?://(127\.0\.0\.1|localhost|\[::1\]):[0-9]*$`)
	// curlShort is short switches of curl written together, the last one with a
	// value: -o, -sSfo, -XPOST is not one.
	curlShort = regexp.MustCompile(`^-[#0-9afgijkLlnNqsSvIGO]*[oHAdwmubcXFTe]$`)
)

// curlValues are the long flags of curl whose value is no address and no file
// of settings: whatever it is, it does not change where curl goes.
var curlValues = words("--output --output-dir --header --user-agent --data --data-raw --data-binary --data-urlencode --write-out " +
	"--max-time --connect-timeout --user --cookie --cookie-jar --request --form --form-string --json --retry --retry-delay --cacert --cert --key --referer --upload-file --range")

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}

	return out
}

var (
	// githubFile is a download from GitHub. With no credential on the line it
	// changes nothing.
	githubFile = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(releases/(latest/)?download|archive)/`)
	// credentials are the flags of curl and wget that can carry one.
	credentials = []string{"--header", "--user", "--oauth2-bearer", "--config", "--netrc", "--netrc-file", "--netrc-optional", "--cookie", "--cert", "--proxy-user", "--proxy-header", "--password", "--http-user", "--http-password"}
)

// carriesCredential says whether a word is a flag that can give a credential,
// also written with fewer letters, or as one of short switches together.
func carriesCredential(a Word) bool {
	name, _, _ := strings.Cut(a.Text, "=")
	if strings.HasPrefix(name, "--") {
		for _, c := range credentials {
			if len(name) > 4 && name != "--head" && strings.HasPrefix(c, name) {
				return true
			}
		}

		return false
	}

	if len(name) < 2 || name[0] != '-' {
		return false
	}

	for _, c := range name[1:] {
		switch {
		case strings.ContainsRune("HuKnbEU", c):
			return true
		case strings.ContainsRune("oAdwmcXFTeQrtyYzCPDhx", c):
			return false // the rest is its value
		}
	}

	return false
}

// classifyHTTP denies an HTTP call to GitHub, or one whose host the gate cannot
// read when the line can carry a credential.
func classifyHTTP(prog string, args []Word) Op {
	credential := false
	for _, a := range args {
		credential = credential || carriesCredential(a)
	}

	value := false // this word is the value of the flag before it
	for _, a := range args {
		isValue := value
		value = false
		fixed := a.Text
		if a.Dynamic {
			fixed = a.Lead
		}

		file := !credential && (prog == "curl" || prog == "wget") && githubFile.MatchString(fixed)
		if strings.Contains(strings.ToLower(a.Text), "github.com") && !file {
			return Op{Deny: "a call to GitHub, or with words the gate cannot read, by " + prog + "; use gh", What: prog}
		}

		if !a.Dynamic {
			value = !isValue && (curlValues[a.Text] || curlShort.MatchString(a.Text))
			continue
		}

		switch {
		case prog == "curl" && !credential, file:
		case prog != "curl":
			return Op{Deny: "a call to GitHub, or with words the gate cannot read, by " + prog + "; use gh", What: prog}
		case a.Splits:
			return Op{Deny: "the shell can make more words of a value here. Put it in double quotes: -o \"$DIR/file\"", What: prog}
		case isValue, urlToPath.MatchString(a.Lead), urlToPort.MatchString(a.Lead):
		default:
			return Op{Deny: "the gate cannot read where this call goes, and it can carry a credential. Write the host out: curl \"https://example.com/$P\"; for GitHub use gh", What: prog}
		}
	}

	return Op{}
}
