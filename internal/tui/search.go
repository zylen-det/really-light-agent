package tui

import "strings"

// searchRank prioritizes title matches over descriptions and prefixes over
// substring matches. A negative result means the item does not match.
func searchRank(query string, titles, descriptions []string) int {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 0
	}
	best := -1
	for _, field := range titles {
		field = strings.ToLower(field)
		rank := -1
		if strings.HasPrefix(field, q) {
			rank = 0
		} else if strings.Contains(field, q) {
			rank = 1
		}
		if rank >= 0 && (best < 0 || rank < best) {
			best = rank
		}
	}
	if best >= 0 {
		return best
	}
	for _, field := range descriptions {
		field = strings.ToLower(field)
		rank := -1
		if strings.HasPrefix(field, q) {
			rank = 2
		} else if strings.Contains(field, q) {
			rank = 3
		}
		if rank >= 0 && (best < 0 || rank < best) {
			best = rank
		}
	}
	return best
}
