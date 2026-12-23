package kindrun

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// kindConfig is a kubeconfig in the form that kind writes.
type kindConfig struct {
	servers  map[string]string // cluster name → server
	contexts map[string]string // context name → cluster name
}

// checkConfig says why a text is not the kubeconfig of the kind cluster name.
// A loopback address is what keeps it on this machine.
func checkConfig(text, name string) error {
	kc, err := parseKindConfig(text)
	if err != nil {
		return err
	}

	ctx := "kind-" + name
	if len(kc.servers) != 1 || kc.contexts[ctx] != ctx || kc.servers[ctx] == "" {
		return fmt.Errorf("kind did not answer with the cluster %s alone", name)
	}

	return loopback(kc.servers[ctx])
}

// loopback refuses a server that is not https://<this machine>:<port>.
func loopback(server string) error {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Port() == "" {
		return errors.New("the address of the cluster is not https://127.0.0.1:<port>")
	}

	if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
		return errors.New("the cluster is not on this machine")
	}

	return nil
}

// kindLine is one line of a file that kind, or kubectl after it, writes. The
// value is plain text with no quote, no comment and no YAML sign.
var kindLine = regexp.MustCompile(`^( *(?:- )?)([A-Za-z-]+):(?: ([A-Za-z0-9+/=._:\[\]-]+|\{\}))?$`)

// kindKeys are the lines that the file may have: the section, the indent and
// the key. The value says whether the line has a value.
var kindKeys = map[string]bool{
	"clusters|- |cluster": false, "clusters|  |name": true,
	"clusters|    |certificate-authority-data": true, "clusters|    |server": true,
	"contexts|- |context": false, "contexts|  |name": true,
	"contexts|    |cluster": true, "contexts|    |user": true, "contexts|    |namespace": true,
	"users|- |name": true, "users|  |user": false,
	"users|    |client-certificate-data": true, "users|    |client-key-data": true,
}

// parseKindConfig reads the file, and refuses a line that it does not know
// and a key that stands twice.
func parseKindConfig(text string) (kindConfig, error) {
	kc := kindConfig{servers: map[string]string{}, contexts: map[string]string{}}
	top, section := map[string]string{}, ""
	item := map[string]string{}
	foreign := func(n int) (kindConfig, error) {
		return kindConfig{}, fmt.Errorf("line %d of the kubeconfig is not one that kind writes", n+1)
	}

	// keep stores the entry that was read.
	keep := func() bool {
		defer func() { item = map[string]string{} }()
		into, value := kc.servers, item["server"]
		switch {
		case len(item) == 0 || section == "users":
			return true
		case section == "contexts":
			into, value = kc.contexts, item["cluster "]
		}

		_, twice := into[item["name"]]
		into[item["name"]] = value
		return !twice && item["name"] != "" && value != ""
	}

	for n, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		m := kindLine.FindStringSubmatch(line)
		if m == nil {
			return foreign(n)
		}

		indent, key, value := m[1], m[2], m[3]
		if indent == "" {
			if _, twice := top[key]; twice || !keep() {
				return foreign(n)
			}

			top[key], section = value, ""
			switch key {
			case "clusters", "contexts", "users":
				section = key
				if value != "" {
					return foreign(n)
				}
			case "apiVersion", "kind", "preferences", "current-context":
			default:
				return foreign(n)
			}

			continue
		}

		hasValue, known := kindKeys[section+"|"+indent+"|"+key]
		if !known || hasValue != (value != "") {
			return foreign(n)
		}

		if indent == "- " && !keep() {
			return foreign(n)
		}

		// "cluster" heads a cluster's entry, and is a value of a context.
		if hasValue && key == "cluster" {
			key = "cluster "
		}

		if _, twice := item[key]; twice {
			return foreign(n)
		}

		item[key] = value
	}

	if !keep() {
		return kindConfig{}, errors.New("the last entry of the kubeconfig is not complete")
	}

	return kc, nil
}
