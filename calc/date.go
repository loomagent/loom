package calc

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// DateInput configures a calendar date computation.
type DateInput struct {
	Date            string
	Add             string
	To              string
	TimeZone        string
	Now             time.Time
	DefaultLocation *time.Location
}

// DateSnapshot describes a single instant in the active timezone.
type DateSnapshot struct {
	ISO       string `json:"iso"`
	Local     string `json:"local,omitempty"`
	TimeZone  string `json:"timeZone,omitempty"`
	Weekday   string `json:"weekday"`
	ISOWeek   string `json:"isoWeek"`
	DayOfYear int    `json:"dayOfYear"`
	Unix      int64  `json:"unix"`
	UnixMs    int64  `json:"unixMs"`
}

// DateBetween describes the signed elapsed and calendar difference between two dates.
type DateBetween struct {
	Calendar string  `json:"calendar"`
	Days     float64 `json:"days"`
	Hours    float64 `json:"hours"`
	Minutes  float64 `json:"minutes"`
	Seconds  float64 `json:"seconds"`
	Ms       int64   `json:"ms"`
}

// DateResult is the output of [ComputeDate].
type DateResult struct {
	ISO       string        `json:"iso"`
	Local     string        `json:"local,omitempty"`
	TimeZone  string        `json:"timeZone,omitempty"`
	Weekday   string        `json:"weekday"`
	ISOWeek   string        `json:"isoWeek"`
	DayOfYear int           `json:"dayOfYear"`
	Unix      int64         `json:"unix"`
	UnixMs    int64         `json:"unixMs"`
	To        *DateSnapshot `json:"to,omitempty"`
	Between   *DateBetween  `json:"between,omitempty"`
}

type calendarDuration struct {
	years   int
	months  int
	weeks   float64
	days    float64
	hours   float64
	minutes float64
	seconds float64
	millis  float64
}

// ComputeDate parses a date, optionally adds a calendar/elapsed duration, and
// optionally computes the difference to a second date in the target timezone.
func ComputeDate(ctx context.Context, in DateInput) (DateResult, error) {
	if err := checkContext(ctx); err != nil {
		return emptyDateResult(), err
	}
	loc, tzName, err := resolveLocation(in.TimeZone, in.DefaultLocation)
	if err != nil {
		return emptyDateResult(), err
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	dateStr := strings.TrimSpace(in.Date)
	if dateStr == "" {
		dateStr = "now"
	}
	base, err := parseDate(dateStr, loc, now)
	if err != nil {
		return emptyDateResult(), err
	}

	if addStr := strings.TrimSpace(in.Add); addStr != "" {
		dur, parseErr := parseDuration(addStr)
		if parseErr != nil {
			return emptyDateResult(), parseErr
		}
		base = addCalendarDuration(base, dur, loc)
	}

	snap := describeInstant(base, loc, tzName)
	out := DateResult{
		ISO:       snap.ISO,
		Local:     snap.Local,
		TimeZone:  snap.TimeZone,
		Weekday:   snap.Weekday,
		ISOWeek:   snap.ISOWeek,
		DayOfYear: snap.DayOfYear,
		Unix:      snap.Unix,
		UnixMs:    snap.UnixMs,
		To:        nil,
		Between:   nil,
	}

	if toStr := strings.TrimSpace(in.To); toStr != "" {
		target, toErr := parseDate(toStr, loc, now)
		if toErr != nil {
			return emptyDateResult(), toErr
		}
		toSnap := describeInstant(target, loc, tzName)
		diff := computeBetween(base, target, loc)
		out.To = &toSnap
		out.Between = &diff
	}
	return out, nil
}

func emptyDateResult() DateResult {
	return DateResult{
		ISO:       "",
		Local:     "",
		TimeZone:  "",
		Weekday:   "",
		ISOWeek:   "",
		DayOfYear: 0,
		Unix:      0,
		UnixMs:    0,
		To:        nil,
		Between:   nil,
	}
}

func resolveLocation(tz string, defaultLoc *time.Location) (*time.Location, string, error) {
	trimmed := strings.TrimSpace(tz)
	if trimmed != "" {
		loc, err := time.LoadLocation(trimmed)
		if err != nil {
			return nil, "", fmt.Errorf("%w: invalid timeZone %q (expected IANA name such as Asia/Shanghai or Europe/Berlin)", ErrSyntax, trimmed)
		}
		if trimmed == "UTC" || trimmed == "Etc/UTC" {
			return time.UTC, "", nil
		}
		return loc, trimmed, nil
	}
	if defaultLoc != nil {
		if defaultLoc == time.UTC || defaultLoc.String() == "UTC" {
			return time.UTC, "", nil
		}
		return defaultLoc, defaultLoc.String(), nil
	}
	return time.UTC, "", nil
}

func parseDate(src string, loc *time.Location, now time.Time) (time.Time, error) {
	if strings.EqualFold(src, "now") {
		return now.UTC(), nil
	}
	if ts, ok := parseUnixTimestamp(src); ok {
		return ts, nil
	}
	rfcLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04Z07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04Z07:00",
	}
	for _, layout := range rfcLayouts {
		if t, err := time.Parse(layout, src); err == nil {
			return t.UTC(), nil
		}
	}
	localLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, src, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%w: unrecognized date %q (use ISO 8601, unix seconds/ms, or 'now')", ErrSyntax, src)
}

func parseUnixTimestamp(src string) (time.Time, bool) {
	if src == "" {
		return time.Time{}, false
	}
	start := 0
	if src[0] == '-' || src[0] == '+' {
		start = 1
	}
	if start >= len(src) {
		return time.Time{}, false
	}
	for i := start; i < len(src); i++ {
		if !isDigit(src[i]) {
			return time.Time{}, false
		}
	}
	val, err := strconv.ParseInt(src, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	const msThreshold = 1_000_000_000_000
	if val >= msThreshold || val <= -msThreshold {
		return time.UnixMilli(val).UTC(), true
	}
	return time.Unix(val, 0).UTC(), true
}

func parseDuration(src string) (calendarDuration, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return zeroDuration(), fmt.Errorf("%w: empty duration", ErrSyntax)
	}
	if strings.HasPrefix(trimmed, "P") || strings.HasPrefix(trimmed, "+P") || strings.HasPrefix(trimmed, "-P") {
		return parseISODuration(trimmed)
	}
	return parseHumanDuration(trimmed)
}

func zeroDuration() calendarDuration {
	return calendarDuration{years: 0, months: 0, weeks: 0, days: 0, hours: 0, minutes: 0, seconds: 0, millis: 0}
}

func parseISODuration(src string) (calendarDuration, error) {
	sign := 1.0
	s := src
	switch s[0] {
	case '-':
		sign = -1
		s = s[1:]
	case '+':
		s = s[1:]
	}
	s = s[1:] // strip 'P'
	if s == "" {
		return zeroDuration(), fmt.Errorf("%w: invalid ISO duration %q", ErrSyntax, src)
	}
	out := zeroDuration()
	inTime := false
	anyPart := false
	i := 0
	for i < len(s) {
		if s[i] == 'T' {
			if inTime {
				return zeroDuration(), fmt.Errorf("%w: invalid ISO duration %q", ErrSyntax, src)
			}
			inTime = true
			i++
			continue
		}
		num, next, err := scanDecimalFloat(s, i)
		if err != nil || next >= len(s) {
			return zeroDuration(), fmt.Errorf("%w: invalid ISO duration %q", ErrSyntax, src)
		}
		unit := s[next]
		i = next + 1
		anyPart = true
		if unitErr := applyISOUnit(&out, unit, inTime, sign, num, src); unitErr != nil {
			return zeroDuration(), unitErr
		}
	}
	if !anyPart {
		return zeroDuration(), fmt.Errorf("%w: invalid ISO duration %q", ErrSyntax, src)
	}
	return out, nil
}

func applyISOUnit(out *calendarDuration, unit byte, inTime bool, sign, num float64, src string) error {
	if !inTime {
		switch unit {
		case 'Y':
			if math.Trunc(num) != num {
				return fmt.Errorf("%w: years must be whole in %q", ErrSyntax, src)
			}
			out.years += int(sign) * int(num)
		case 'M':
			if math.Trunc(num) != num {
				return fmt.Errorf("%w: months must be whole in %q", ErrSyntax, src)
			}
			out.months += int(sign) * int(num)
		case 'W':
			out.weeks += sign * num
		case 'D':
			out.days += sign * num
		default:
			return fmt.Errorf("%w: invalid date unit %q in ISO duration %q", ErrSyntax, unit, src)
		}
		return nil
	}
	switch unit {
	case 'H':
		out.hours += sign * num
	case 'M':
		out.minutes += sign * num
	case 'S':
		whole := math.Trunc(num)
		out.seconds += sign * whole
		out.millis += sign * math.Round((num-whole)*1000)
	default:
		return fmt.Errorf("%w: invalid time unit %q in ISO duration %q", ErrSyntax, unit, src)
	}
	return nil
}

func parseHumanDuration(src string) (calendarDuration, error) {
	sign, s := stripDurationSign(src)
	out := zeroDuration()
	i := 0
	anyPart := false
	for i < len(s) {
		i = skipDurationSeparators(s, i)
		if i >= len(s) {
			break
		}
		num, unit, next, err := scanHumanDurationPart(s, i, src)
		if err != nil {
			return zeroDuration(), err
		}
		if unitErr := applyHumanUnit(&out, unit, sign, num, src); unitErr != nil {
			return zeroDuration(), unitErr
		}
		i = next
		anyPart = true
	}
	if !anyPart {
		return zeroDuration(), fmt.Errorf("%w: invalid duration %q", ErrSyntax, src)
	}
	return out, nil
}

func stripDurationSign(src string) (float64, string) {
	switch src[0] {
	case '-':
		return -1, src[1:]
	case '+':
		return 1, src[1:]
	default:
		return 1, src
	}
}

func skipDurationSeparators(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
		i++
	}
	return i
}

func scanHumanDurationPart(s string, i int, src string) (float64, string, int, error) {
	num, next, err := scanDecimalFloat(s, i)
	if err != nil {
		return 0, "", i, fmt.Errorf("%w: invalid duration %q (use e.g. '3d 4h', '-90m', '1y 2mo', or 'P1DT2H')", ErrSyntax, src)
	}
	i = next
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	unitStart := i
	for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
		i++
	}
	unit := s[unitStart:i]
	if unit == "" {
		return 0, "", i, fmt.Errorf("%w: missing unit in duration %q", ErrSyntax, src)
	}
	return num, unit, i, nil
}

func applyHumanUnit(out *calendarDuration, unit string, sign, num float64, src string) error {
	key := strings.ToLower(unit)
	if unit == "M" {
		key = "mo"
	}
	switch key {
	case "y", "yr", "yrs", "year", "years":
		if math.Trunc(num) != num {
			return fmt.Errorf("%w: years must be whole in %q", ErrSyntax, src)
		}
		out.years += int(sign) * int(num)
	case "mo", "mon", "mons", "month", "months":
		if math.Trunc(num) != num {
			return fmt.Errorf("%w: months must be whole in %q", ErrSyntax, src)
		}
		out.months += int(sign) * int(num)
	case "w", "wk", "wks", "week", "weeks":
		out.weeks += sign * num
	case "d", "day", "days":
		out.days += sign * num
	case "h", "hr", "hrs", "hour", "hours":
		out.hours += sign * num
	case "m", tokenMin, "mins", "minute", "minutes":
		out.minutes += sign * num
	case "s", "sec", "secs", "second", "seconds":
		out.seconds += sign * num
	case "ms", "msec", "millisecond", "milliseconds":
		out.millis += sign * num
	default:
		return fmt.Errorf("%w: unknown duration unit %q (supported: y mo w d h m s ms)", ErrSyntax, unit)
	}
	return nil
}

func scanDecimalFloat(s string, start int) (float64, int, error) {
	i := start
	hasDigits := false
	for i < len(s) && isDigit(s[i]) {
		i++
		hasDigits = true
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
			hasDigits = true
		}
	}
	if !hasDigits {
		return 0, start, ErrSyntax
	}
	v, err := strconv.ParseFloat(s[start:i], 64)
	if err != nil {
		return 0, start, err
	}
	return v, i, nil
}

func addCalendarDuration(base time.Time, dur calendarDuration, loc *time.Location) time.Time {
	w := base.In(loc)
	totalMonths := (w.Year()*12 + int(w.Month()) - 1) + dur.years*12 + dur.months
	year := floorDiv(totalMonths, 12)
	month := time.Month(totalMonths - year*12 + 1)

	lastDay := daysInMonth(year, month)
	day := min(w.Day(), lastDay)

	totalDays := dur.weeks*7 + dur.days
	wholeDays := int(math.Trunc(totalDays))
	fracDays := totalDays - float64(wholeDays)

	wall := time.Date(year, month, day+wholeDays, w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc)
	elapsedMs := math.Round(fracDays*86_400_000 + dur.hours*3_600_000 + dur.minutes*60_000 + dur.seconds*1_000 + dur.millis)
	return wall.Add(time.Duration(int64(elapsedMs)) * time.Millisecond).UTC()
}

func floorDiv(a, b int) int {
	q := a / b
	if (a^b) < 0 && a%b != 0 {
		q--
	}
	return q
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func describeInstant(instant time.Time, loc *time.Location, tzName string) DateSnapshot {
	utc := instant.UTC()
	localTime := utc.In(loc)
	isoYear, isoWeek := localTime.ISOWeek()

	localStr := ""
	if tzName != "" {
		localStr = formatISO(localTime)
	}
	return DateSnapshot{
		ISO:       formatISO(utc),
		Local:     localStr,
		TimeZone:  tzName,
		Weekday:   localTime.Weekday().String(),
		ISOWeek:   fmt.Sprintf("%04d-W%02d", isoYear, isoWeek),
		DayOfYear: localTime.YearDay(),
		Unix:      utc.Unix(),
		UnixMs:    utc.UnixMilli(),
	}
}

func formatISO(t time.Time) string {
	if t.Nanosecond() == 0 {
		return t.Format(time.RFC3339)
	}
	return t.Format(time.RFC3339Nano)
}

func computeBetween(a, b time.Time, loc *time.Location) DateBetween {
	sign := int64(1)
	lo, hi := a.UTC(), b.UTC()
	if b.Before(a) {
		sign = -1
		lo, hi = hi, lo
	}
	ms := hi.Sub(lo).Milliseconds()

	wl := lo.In(loc)
	wh := hi.In(loc)
	months := (wh.Year()-wl.Year())*12 + int(wh.Month()-wl.Month())
	for months > 0 && addCalendarDuration(lo, calendarDuration{years: 0, months: months, weeks: 0, days: 0, hours: 0, minutes: 0, seconds: 0, millis: 0}, loc).After(hi) {
		months--
	}
	at := addCalendarDuration(lo, calendarDuration{years: 0, months: months, weeks: 0, days: 0, hours: 0, minutes: 0, seconds: 0, millis: 0}, loc)

	days := 0
	for {
		next := addCalendarDuration(at, calendarDuration{years: 0, months: 0, weeks: 0, days: 1, hours: 0, minutes: 0, seconds: 0, millis: 0}, loc)
		if next.After(hi) {
			break
		}
		at = next
		days++
	}
	restMs := hi.Sub(at).Milliseconds()
	cal := formatCalendarParts(sign, months, days, restMs)

	signedMs := sign * ms
	return DateBetween{
		Calendar: cal,
		Days:     float64(signedMs) / 86_400_000,
		Hours:    float64(signedMs) / 3_600_000,
		Minutes:  float64(signedMs) / 60_000,
		Seconds:  float64(signedMs) / 1_000,
		Ms:       signedMs,
	}
}

func formatCalendarParts(sign int64, months, days int, restMs int64) string {
	var parts []string
	if y := months / 12; y > 0 {
		parts = append(parts, fmt.Sprintf("%dy", y))
	}
	if mo := months % 12; mo > 0 {
		parts = append(parts, fmt.Sprintf("%dmo", mo))
	}
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if h := restMs / 3_600_000; h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
		restMs %= 3_600_000
	}
	if m := restMs / 60_000; m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
		restMs %= 60_000
	}
	if s := restMs / 1_000; s > 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
		restMs %= 1_000
	}
	if restMs > 0 {
		parts = append(parts, fmt.Sprintf("%dms", restMs))
	}
	if len(parts) == 0 {
		return "0s"
	}
	joined := strings.Join(parts, " ")
	if sign < 0 {
		return "-" + joined
	}
	return joined
}
