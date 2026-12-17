package dialoguelab

import (
	"reflect"
	"strings"
	"testing"
)

// The excerpts below follow the shape of the pages the lab reads: a series
// page with an [S.EE] heading for each episode, and one season page of a
// series whose main page is only a list of seasons. They are written out by
// hand for this test, not saved from the live pages.
const (
	seriesExcerpt = `Harbor Lights is a fictional series.

==Season 1==
===The Lamp Room: Part 2 [1.02]===
:'''Mara''': Says me! I'm not losing this race 'cause you got your [[boat]] sunk!
:'''Dov''': ''[smirking]'' Back off, harbor-glamor!
{{line}}
:'''Ines''': (interview) I'm a '''gull'''!<ref>A cut line.</ref>
** From the opening scene
*'''Captain Ito''': Welcome to [[Pier Nine|port]]!
==Cast==
:'''Captain Ito''': A line under a section that holds no quotes.
`
	seasonPageExcerpt = `==Episode 2 [9.02]==
:'''Captain Ito''': Where's the lamp? It's [[dark|DARK]]!<br />Get out!
:''[the captain storms off]''
:First Mate Vale: A label with no bold type.
----
*'''Captain Ito:''' Barnacles!
==Taglines==
*Not a quote.
==Episode 3==
:'''Deckhand''': Yes, captain.
`
	// navExcerpt is the season navigation a series page puts under its title,
	// as a Wikiquote series page writes it: a bold label, one link per
	// season labeled with its number, and a link to the main page.
	navExcerpt = `==Episode 5 [9.05]==
:'''Seasons:''' [[Harbor Lights (season 1)|1]] [[Harbor Lights (season 2)|2]] [[Harbor Lights (season 3)|3]] | [[Harbor Lights|Main]]
`
)

func TestParseWikiquote(t *testing.T) {
	long := "==A [1.01]==\n:'''X''': " + strings.Repeat("word ", 300) + "\n----\n:'''Y''': Short enough.\n"
	tests := []struct {
		name       string
		wikitext   string
		pageSeason int
		want       []Exchange
	}{
		{
			name:     "a series page ties each exchange to the episode its heading names",
			wikitext: seriesExcerpt,
			want: []Exchange{
				{Season: 1, Episode: 2, Lines: []QuoteLine{
					{"Mara", "Says me! I'm not losing this race 'cause you got your boat sunk!"},
					{"Dov", "Back off, harbor-glamor!"},
				}},
				{Season: 1, Episode: 2, Lines: []QuoteLine{{"Ines", "I'm a gull!"}}},
				{Season: 1, Episode: 2, Lines: []QuoteLine{{"Captain Ito", "Welcome to port!"}}},
			},
		},
		{
			name:       "a season page ties a heading with no code to the season",
			wikitext:   seasonPageExcerpt,
			pageSeason: 9,
			want: []Exchange{
				{Season: 9, Episode: 2, Lines: []QuoteLine{
					{"Captain Ito", "Where's the lamp? It's DARK! Get out!"},
					{"First Mate Vale", "A label with no bold type."},
				}},
				{Season: 9, Episode: 2, Lines: []QuoteLine{{"Captain Ito", "Barnacles!"}}},
				{Season: 9, Lines: []QuoteLine{{"Deckhand", "Yes, captain."}}},
			},
		},
		{
			name:       "a season navigation line is no quote",
			wikitext:   navExcerpt,
			pageSeason: 9,
			want:       nil,
		},
		{
			name:     "an exchange over 1200 characters is dropped",
			wikitext: long,
			want:     []Exchange{{Season: 1, Episode: 1, Lines: []QuoteLine{{"Y", "Short enough."}}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseWikiquote(tt.wikitext, tt.pageSeason)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseWikiquote returned\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}
