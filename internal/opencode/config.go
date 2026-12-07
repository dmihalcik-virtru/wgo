package opencode

import (
	"encoding/json"
	"fmt"
)

const registration = "./plugins/wgo"

type token struct {
	value      string
	start, end int
}

// tokens strips JSONC comments for validation while retaining source offsets.
func tokens(src []byte) ([]token, []byte, error) {
	clean := append([]byte(nil), src...)
	var out []token
	for i := 0; i < len(src); {
		switch {
		case src[i] == ' ' || src[i] == '\n' || src[i] == '\r' || src[i] == '\t':
			i++
		case i+1 < len(src) && src[i] == '/' && src[i+1] == '/':
			start := i
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			for j := start; j < i; j++ {
				clean[j] = ' '
			}
		case i+1 < len(src) && src[i] == '/' && src[i+1] == '*':
			start := i
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 >= len(src) {
				return nil, nil, fmt.Errorf("unterminated JSONC comment")
			}
			i += 2
			for j := start; j < i; j++ {
				if clean[j] != '\n' {
					clean[j] = ' '
				}
			}
		case src[i] == '"':
			start := i
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '"' {
					i++
					break
				}
				i++
			}
			if i > len(src) || src[i-1] != '"' || i == start+1 {
				return nil, nil, fmt.Errorf("unterminated JSONC string")
			}
			out = append(out, token{string(src[start:i]), start, i})
		default:
			start := i
			for i < len(src) && src[i] != ' ' && src[i] != '\n' && src[i] != '\r' && src[i] != '\t' && src[i] != ',' && src[i] != ':' && src[i] != '{' && src[i] != '}' && src[i] != '[' && src[i] != ']' && src[i] != '/' {
				i++
			}
			if i == start {
				i++
			}
			out = append(out, token{string(src[start:i]), start, i})
		}
	}
	// JSONC permits trailing commas; blank those only in the validation copy.
	for i := 0; i+1 < len(out); i++ {
		if out[i].value == "," && (out[i+1].value == "]" || out[i+1].value == "}") {
			clean[out[i].start] = ' '
		}
	}
	if !json.Valid(clean) {
		return nil, nil, fmt.Errorf("invalid opencode.jsonc")
	}
	return out, clean, nil
}

type pluginEntry struct {
	first, last int // token indices, excluding commas
	name        string
}

func pluginArray(ts []token, clean []byte) (int, int, []pluginEntry, error) {
	if len(ts) < 2 || ts[0].value != "{" {
		return 0, 0, nil, fmt.Errorf("opencode.jsonc must contain an object")
	}
	depth := 0
	for i, t := range ts {
		switch t.value {
		case "{", "[":
			depth++
		case "}", "]":
			depth--
		}
		if depth != 1 || t.value != `"plugins"` || i+2 >= len(ts) || ts[i+1].value != ":" {
			continue
		}
		if ts[i+2].value != "[" {
			return 0, 0, nil, fmt.Errorf("opencode.jsonc plugins must be an array")
		}
		open := i + 2
		var entries []pluginEntry
		for j := open + 1; j < len(ts); j++ {
			switch ts[j].value {
			case "]":
				return open, j, entries, nil
			case ",":
				continue
			case "{":
				start := j
				for depth := 1; depth > 0; {
					j++ // tokens already validated the full JSON document
					switch ts[j].value {
					case "{":
						depth++
					case "}":
						depth--
					}
				}
				var entry struct {
					Package string `json:"package"`
				}
				if err := json.Unmarshal(clean[ts[start].start:ts[j].end], &entry); err != nil || entry.Package == "" {
					return 0, 0, nil, fmt.Errorf("opencode.jsonc plugin objects must name a package")
				}
				entries = append(entries, pluginEntry{start, j, entry.Package})
			default:
				var name string
				if ts[j].value[0] != '"' || json.Unmarshal([]byte(ts[j].value), &name) != nil {
					return 0, 0, nil, fmt.Errorf("opencode.jsonc plugins must contain strings or package objects")
				}
				entries = append(entries, pluginEntry{j, j, name})
			}
		}
		return 0, 0, nil, fmt.Errorf("unterminated plugins array")
	}
	return -1, -1, nil, nil
}

func updateConfig(src []byte, add bool) ([]byte, bool, error) {
	if len(src) == 0 {
		if add {
			return []byte("{\n  \"plugins\": [\"./plugins/wgo\"]\n}\n"), true, nil
		}
		return src, false, nil
	}
	ts, clean, err := tokens(src)
	if err != nil {
		return nil, false, err
	}
	open, close, entries, err := pluginArray(ts, clean)
	if err != nil {
		return nil, false, err
	}
	if open < 0 {
		if !add {
			return src, false, nil
		}
		insert := `"plugins": ["./plugins/wgo"]`
		if len(ts) > 2 {
			insert += ", "
		}
		return splice(src, ts[0].end, ts[0].end, insert), true, nil
	}
	for k, entry := range entries {
		if entry.name != registration {
			continue
		}
		if add {
			return src, false, nil
		}
		start, end := ts[entry.first].start, ts[entry.last].end
		if entry.last+1 < close && ts[entry.last+1].value == "," {
			end = ts[entry.last+1].end
		} else if k > 0 && ts[entry.first-1].value == "," {
			start = ts[entry.first-1].start
		}
		return splice(src, start, end, ""), true, nil
	}
	if !add {
		return src, false, nil
	}
	insert := `"./plugins/wgo"`
	if len(entries) > 0 {
		insert += ", "
	}
	return splice(src, ts[open].end, ts[open].end, insert), true, nil
}

func splice(src []byte, start, end int, insert string) []byte {
	out := make([]byte, 0, len(src)+len(insert)-(end-start))
	out = append(out, src[:start]...)
	out = append(out, insert...)
	return append(out, src[end:]...)
}
