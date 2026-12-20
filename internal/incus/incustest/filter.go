package incustest

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// parseNameFilter reads a filter on instance names the way incusd does (7.7,
// internal/filter): words split at spaces; a value that begins with a quote ends at a
// LATER word that ends with one, so a quoted value without a space is never closed;
// names are compared as whole regular expressions, whatever their case. Only the parts
// that a request of ours may use: "name eq|ne VALUE", joined by "and". Anything else fails.
func parseNameFilter(s string) (func(name string) bool, error) {
	words := strings.Fields(s)
	type clause struct {
		ne bool
		re *regexp.Regexp
	}
	var clauses []clause
	for i := 0; i < len(words); {
		if len(words)-i < 3 {
			return nil, errors.New("clause has no value")
		}
		field, op, value := words[i], words[i+1], words[i+2]
		i += 3
		if field != "name" || op != "eq" && op != "ne" {
			return nil, fmt.Errorf("the fake doesn't know %q %q", field, op)
		}
		if strings.HasPrefix(value, `"`) {
			value = value[1:]
			for closed := false; !closed; i++ {
				if i == len(words) {
					return nil, errors.New("unterminated quote")
				}
				w, end := strings.CutSuffix(words[i], `"`)
				value, closed = value+" "+w, end
			}
		}
		re, err := regexp.Compile("(?i)^" + value + "$")
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, clause{op == "ne", re})
		if i < len(words) {
			if words[i] != "and" {
				return nil, errors.New("invalid clause composition")
			}
			if i++; i == len(words) {
				return nil, errors.New("unterminated compound clause")
			}
		}
	}
	return func(name string) bool {
		for _, c := range clauses {
			if c.re.MatchString(name) == c.ne {
				return false
			}
		}
		return true
	}, nil
}
