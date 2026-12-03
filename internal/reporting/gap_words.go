package reporting

import (
	"fmt"
	"time"
)

// FormatGap is a gap between vehicles in minutes and seconds, "2 min 10 s",
// the seconds left out when there are none and the minutes when there are
// none.
func FormatGap(d time.Duration) string {
	m, sec := int(d/time.Minute), int(d%time.Minute/time.Second)
	switch {
	case m == 0:
		return fmt.Sprintf("%d s", sec)
	case sec == 0:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d min %d s", m, sec)
}
