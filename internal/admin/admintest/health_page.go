package admintest

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	healthTableBody = regexp.MustCompile(`(?s)<table id="([a-z-]+)".*?<tbody[^>]*>(.*?)</tbody>`)
	healthTableRow  = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	healthTableCell = regexp.MustCompile(`(?s)<td class="([^"]*)">(.*?)</td>`)
)

// HealthCell is one table cell: its text and its class attribute.
type HealthCell struct {
	Text, Class string
}

// HealthTableRows returns the body rows of the table with the given id.
func HealthTableRows(t *testing.T, page, id string) [][]HealthCell {
	t.Helper()
	for _, table := range healthTableBody.FindAllStringSubmatch(page, -1) {
		if table[1] != id {
			continue
		}
		var rows [][]HealthCell
		for _, row := range healthTableRow.FindAllStringSubmatch(table[2], -1) {
			var cells []HealthCell
			for _, cell := range healthTableCell.FindAllStringSubmatch(row[1], -1) {
				cells = append(cells, HealthCell{Text: strings.TrimSpace(cell[2]), Class: cell[1]})
			}
			rows = append(rows, cells)
		}
		return rows
	}
	t.Fatalf("no table %q on the page", id)
	return nil
}

func HealthColumn(rows [][]HealthCell, i int) []string {
	texts := make([]string, 0, len(rows))
	for _, row := range rows {
		texts = append(texts, row[i].Text)
	}
	return texts
}

func HealthCountText(n uint64) string { return strconv.FormatUint(n, 10) }
