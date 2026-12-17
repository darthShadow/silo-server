package dialoguelab

import (
	"fmt"
	"reflect"
	"testing"
)

// TestPickQuoteSeasons pins which season pages Famous quotes reads: the ones
// nearest the viewer's next-up season, so a viewer in season 9 sees season 9.
func TestPickQuoteSeasons(t *testing.T) {
	seasons := func(links []SeasonLink) []int {
		var out []int
		for _, l := range links {
			out = append(out, l.Season)
		}
		return out
	}
	var links []SeasonLink
	all := map[int]bool{}
	for s := 1; s <= 24; s++ {
		links = append(links, SeasonLink{Season: s, Title: fmt.Sprintf("Show/Season %d", s)})
		all[s] = true
	}
	tests := []struct {
		name string
		have map[int]bool
		near int
		want []int
	}{
		{name: "the six nearest season 9 include it and a tie goes to the earlier season", have: all, near: 9, want: []int{6, 7, 8, 9, 10, 11}},
		{name: "no near season reads the lowest six", have: all, near: 0, want: []int{1, 2, 3, 4, 5, 6}},
		{name: "past the last season reads the last six", have: all, near: 30, want: []int{19, 20, 21, 22, 23, 24}},
		{name: "a season with no files is skipped", have: map[int]bool{1: true, 2: true, 9: true, 10: true}, near: 9, want: []int{1, 2, 9, 10}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := seasons(pickQuoteSeasons(links, tt.have, tt.near, maxQuoteSeasonPages))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pickQuoteSeasons(near %d) read seasons %v, want %v", tt.near, got, tt.want)
			}
		})
	}
}
