package arrivals

// ReadAgain is readAgain.
const ReadAgain = readAgain

// Learn is learn, and Kept what a Table keeps for one stop pair, kind of day
// and hour, for tests of what a replay's own learning comes to.
func (t *Table) Learn(st Stretch) { t.learn(st) }

func (t *Table) Kept(from, to string, dayType DayType, hour int) (runs int, tookS, scheduledS float64) {
	k := t.slots[slot{stopPair{from, to}, dayType, hour}]
	return k.runs, k.took, k.scheduled
}
