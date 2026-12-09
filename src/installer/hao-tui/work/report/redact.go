package report

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

const (
	secretNames = `(?:password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|auth(?:orization)?|cookie|session)`
	userAlias   = "USER"
)

var (
	reHome        = regexp.MustCompile(`(/Users/)([^/\s"'\\]+)`)
	reLabelSerial = regexp.MustCompile(`(?i)((?:IOPlatformSerialNumber|serial[ _-]?number|SerialNumber|IOPlatformUUID|Hardware UUID|Provisioning UDID)["']?\s*(?:\([^)]*\))?\s*[:=]\s*["']?)([^"'\s,<]+)`)
	reLabelWiFi   = regexp.MustCompile(`(?i)((?:SSID(?:_STR)?|Network ?Name|Current Network Information)["']?\s*[:=]\s*["']?)([^"'\n,<]+)`)
	reURLSecret   = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^/\s@:]+(?::[^/\s@]*)?@`)
	reURLQuery    = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s?#"']+)\?[^\s#"']+`)
	reURLFragment = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s#"']+)#[^\s#"']+`)
	reSecretField = regexp.MustCompile(`(?i)("[A-Za-z0-9_-]*` + secretNames + `[A-Za-z0-9_-]*"\s*:\s*)"(?:[^"\\]|\\.)*"`)
	reBearer      = regexp.MustCompile(`(?i)(\b(?:Bearer|Basic|token)\s+)[^\s"',;&]+`)
	reSecretWord  = regexp.MustCompile(`(?i)(\b[A-Za-z0-9_-]*` + secretNames + `[A-Za-z0-9_-]*\s*[=:]\s*)((?:(?:Bearer|Basic)\s+)?[^\s"',;&]+)`)
	reSecretKey   = regexp.MustCompile(`(?i)` + secretNames)
	reSecretFlag  = regexp.MustCompile(`(?i)^--?[A-Za-z0-9_-]*` + secretNames + `[A-Za-z0-9_-]*$`)
	reSecretAsgn  = regexp.MustCompile(`(?i)^(--?[A-Za-z0-9_-]*` + secretNames + `[A-Za-z0-9_-]*=)`)
	reEmail       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	reMAC         = regexp.MustCompile(`\b[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2}){5}\b`)
	reIPv4        = regexp.MustCompile(`(?:^|[^\w.])(\d{1,3}(?:\.\d{1,3}){3})(?:$|[^\w.])`)
	reIPv6        = regexp.MustCompile(`(?:^|[^\w:.])([0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:%[\w.]+)?)(?:$|[^\w:])`)
)

var keepIP = map[string]bool{
	"127.0.0.1": true,
	"0.0.0.0":   true,
	"::1":       true,
	"::":        true,
}

// RedactJSON returns a copy of decoded JSON VALUE with secret keys, secret flags, and --secret=... arguments
// replaced with "[removed]", matching tools/hao/src/report.py redact().
func RedactJSON(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if reSecretKey.MatchString(k) {
				out[k] = "[removed]"
			} else {
				out[k] = RedactJSON(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		hide := false
		for i, item := range v {
			if hide {
				out[i] = "[removed]"
			} else {
				out[i] = RedactJSON(item)
			}
			s, ok := item.(string)
			hide = ok && reSecretFlag.MatchString(s)
		}
		return out
	case string:
		if m := reSecretAsgn.FindStringSubmatch(v); m != nil {
			return m[1] + "[removed]"
		}
		return v
	default:
		return value
	}
}

// Secrets collects identifying strings for this Mac and user ({text: replacement}) to scrub before writing.
func Secrets(ctx context.Context, host engine.Host, env map[string]string) map[string]string {
	found := map[string]string{}
	if host != nil {
		if out, err := host.Run(ctx, "ioreg", "-a", "-r", "-d", "1", "-c", "IOPlatformExpertDevice"); err == nil && len(out) > 0 {
			if v, err := engine.DecodePlist(out); err == nil {
				var pe engine.Dict
				switch x := v.(type) {
				case []any:
					if len(x) > 0 {
						pe = engine.AsDict(x[0])
					}
				default:
					pe = engine.AsDict(v)
				}
				if s := pe.Str("IOPlatformSerialNumber"); s != "" {
					found[s] = "[serial]"
				}
				if s := pe.Str("IOPlatformUUID"); s != "" {
					found[s] = "[uuid]"
				}
			}
		}
		for _, argv := range [][]string{
			{"scutil", "--get", "ComputerName"},
			{"scutil", "--get", "LocalHostName"},
			{"hostname"},
		} {
			if name := runOut(ctx, host, argv...); name != "" {
				found[name] = "[computer name]"
				if short, _, ok := strings.Cut(name, "."); ok && short != "" {
					found[short] = "[computer name]"
				}
			}
		}
	}
	for _, key := range []string{"SUDO_USER", "USER", "LOGNAME"} {
		if u := env[key]; u != "" && u != "root" {
			found[u] = userAlias
			if host != nil {
				if full := runOut(ctx, host, "id", "-F", u); full != "" {
					found[full] = "[name]"
				}
			}
		}
	}
	if home := env["HOME"]; strings.HasPrefix(home, "/Users/") && strings.Count(home, "/") == 2 {
		found[home[len("/Users/"):]] = userAlias
	}
	for k := range found {
		if len(k) < 3 {
			delete(found, k)
		}
	}
	return found
}

// Scrub removes private data (dynamic secrets + static patterns) from TEXT, matching tools/hao/src/report.py scrub().
func Scrub(text string, private map[string]string) string {
	text = reHome.ReplaceAllStringFunc(text, func(m string) string {
		parts := reHome.FindStringSubmatch(m)
		if len(parts) == 3 && parts[2] == "Shared" {
			return m
		}
		return "/Users/" + userAlias
	})
	text = reLabelSerial.ReplaceAllString(text, "${1}[removed]")
	text = reLabelWiFi.ReplaceAllString(text, "${1}[wifi]")
	text = reURLSecret.ReplaceAllString(text, "${1}[credentials]@")
	text = reSecretField.ReplaceAllString(text, `${1}"[removed]"`)
	text = reBearer.ReplaceAllString(text, "${1}[removed]")
	text = reSecretWord.ReplaceAllStringFunc(text, func(m string) string {
		sub := reSecretWord.FindStringSubmatch(m)
		if len(sub) == 3 && strings.HasPrefix(sub[2], "[removed]") {
			return m
		}
		return sub[1] + "[removed]"
	})
	text = reURLFragment.ReplaceAllString(text, "${1}#[fragment]")
	text = reURLQuery.ReplaceAllString(text, "${1}?[query]")
	text = reEmail.ReplaceAllString(text, "[email]")
	text = reMAC.ReplaceAllString(text, "[hardware address]")
	text = replaceIPMatches(text, reIPv4)
	text = replaceIPMatches(text, reIPv6)
	text = scrubVolumes(text)

	keys := make([]string, 0, len(private))
	for k := range private {
		if len(k) >= 3 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	for _, secret := range keys {
		text = replaceWordBounded(text, secret, private[secret])
	}
	return text
}

func replaceIPMatches(text string, re *regexp.Regexp) string {
	// Loop because boundary character of one match may precede the next match.
	var out strings.Builder
	pos := 0
	for pos < len(text) {
		loc := re.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			out.WriteString(text[pos:])
			break
		}
		start, end := pos+loc[2], pos+loc[3]
		cand := text[start:end]
		out.WriteString(text[pos:start])
		if isScrubbedIP(cand) {
			out.WriteString("[ip address]")
		} else {
			out.WriteString(cand)
		}
		pos = end
	}
	return out.String()
}

func isScrubbedIP(s string) bool {
	if keepIP[s] {
		return false
	}
	addrPart := s
	if base, _, ok := strings.Cut(s, "%"); ok {
		addrPart = base
	}
	if _, err := netip.ParseAddr(addrPart); err != nil {
		return false
	}
	if strings.Contains(s, ":") && !strings.ContainsAny(s, "0123456789") {
		return false
	}
	return true
}

func isAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func replaceWordBounded(text, needle, repl string) string {
	if needle == "" {
		return text
	}
	var out strings.Builder
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], needle)
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		start := i + idx
		end := start + len(needle)
		leftOK := start == 0 || !isAlnum(text[start-1])
		rightOK := end == len(text) || !isAlnum(text[end])
		if leftOK && rightOK {
			out.WriteString(text[i:start])
			out.WriteString(repl)
			i = end
		} else {
			out.WriteString(text[i : start+1])
			i = start + 1
		}
	}
	return out.String()
}

func scrubVolumes(text string) string {
	const prefix = "/Volumes/"
	var out strings.Builder
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], prefix)
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		start := i + idx
		after := start + len(prefix)
		out.WriteString(text[i:start])
		rest := text[after:]
		if keepVolPrefix(rest, "HAO") || keepVolPrefix(rest, "HAOBOOT") {
			out.WriteString(prefix)
			i = after
			continue
		}
		n := 0
		for n < len(rest) && !strings.ContainsRune("/\"\n,;()[]", rune(rest[n])) {
			n++
		}
		if n == 0 {
			out.WriteString(prefix)
			i = after
			continue
		}
		out.WriteString("/Volumes/[volume]")
		i = after + n
	}
	return out.String()
}

func keepVolPrefix(rest, name string) bool {
	if !strings.HasPrefix(rest, name) {
		return false
	}
	if len(rest) == len(name) {
		return true
	}
	switch rest[len(name)] {
	case '/', '"', '\'', ' ', '\t', '\r', '\n', '\f', '\v', ',', ';', ')', ']':
		return true
	}
	return false
}

func runOut(ctx context.Context, host engine.Host, argv ...string) string {
	out, err := host.Run(ctx, argv...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
