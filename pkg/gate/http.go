package gate

// http.go reads curl, wget and the like. They may not reach GitHub, where they
// could merge with the token of gh. So the gate must see the host.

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

// classifyHTTP denies an HTTP call to GitHub, or one whose host the gate cannot
// read.
func classifyHTTP(prog string, args []Word) Op {
	value := false // this word is the value of the flag before it
	for _, a := range args {
		isValue := value
		value = false
		if strings.Contains(strings.ToLower(a.Text), "github.com") {
			return Op{Deny: "a call to GitHub, or with words the gate cannot read, by " + prog + "; use gh", What: prog}
		}

		if !a.Dynamic {
			value = !isValue && (curlValues[a.Text] || curlShort.MatchString(a.Text))
			continue
		}

		switch {
		case prog != "curl":
			return Op{Deny: "a call to GitHub, or with words the gate cannot read, by " + prog + "; use gh", What: prog}
		case a.Splits:
			return Op{Deny: "the shell can make more words of a value here. Put it in double quotes: -o \"$DIR/file\"", What: prog}
		case isValue, urlToPath.MatchString(a.Lead), urlToPort.MatchString(a.Lead):
		default:
			return Op{Deny: "the gate cannot read where this call goes. Write the host out: curl \"https://example.com/$P\"; for GitHub use gh", What: prog}
		}
	}

	return Op{}
}
