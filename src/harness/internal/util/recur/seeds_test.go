package recur

import "testing"

// parseSeeds are the compiled-in rule seeds of FuzzParse (QG-6): a plain daily
// rule, a zoned monthly rule with BYSETPOS, a yearly rule by negative week number
// and a minutely rule bounded by UNTIL.
var parseSeeds = []string{
	"DTSTART:20260101T090000Z\nRRULE:FREQ=DAILY",
	"DTSTART;TZID=America/New_York:19970930T090000\nRRULE:FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1",
	"DTSTART:20200101T090000Z\nRRULE:FREQ=YEARLY;BYWEEKNO=-1;BYDAY=MO;COUNT=2",
	"DTSTART:20260101T090000Z\nRRULE:FREQ=MINUTELY;INTERVAL=7;UNTIL=20260102T000000Z",
}

// addParseSeeds registers each of parseSeeds, parsed in authoring mode, with f.
func addParseSeeds(f *testing.F) {
	for _, s := range parseSeeds {
		f.Add(s, true)
	}
}

// cronSeeds are the compiled-in seeds of FuzzParseCron: a fixed-hour rule in a
// zone with clock changes, a wildcard-hour step, names and ranges with a step,
// and a date that never comes.
var cronSeeds = [][2]string{
	{"30 2 * * *", "America/New_York"},
	{"*/15 * * * *", "Australia/Lord_Howe"},
	{"0 9-17/4 1,15 JAN-MAR mon-fri", "UTC"},
	{"0 0 30 2 *", "UTC"},
}

// addCronSeeds registers each of cronSeeds with f.
func addCronSeeds(f *testing.F) {
	for _, s := range cronSeeds {
		f.Add(s[0], s[1])
	}
}
