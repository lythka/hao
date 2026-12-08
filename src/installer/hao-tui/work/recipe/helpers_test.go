package recipe

import (
	"encoding/json"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

func unixTime(s int64) time.Time { return time.Unix(s, 0) }

// encodeLine is V as json.dumps(V) writes it on one line.
func encodeLine(v any) (string, error) {
	b, err := pyjson.Encode(v, pyjson.Style{Indent: -1})
	return string(b), err
}

// objects makes deferred entries of path, after pairs.
func objects(pairs []any) []pyjson.Object {
	var out []pyjson.Object
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, pyjson.Object{{Key: "path", Value: pairs[i]}, {Key: "after", Value: pairs[i+1]}})
	}
	return out
}

func jsonUnmarshal(text string, v any) error { return json.Unmarshal([]byte(text), v) }
