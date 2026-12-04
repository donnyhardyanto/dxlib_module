// Package migrate moves a PostgreSQL database up and down a chain of migrations. The database records each applied
// migration: its id, its checksum, and its SQL, so that a tool carrying an older chain can still take it back down.
// It imports nothing of the reset tool, so an install that keeps its data uses the same code.
package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Migration is one step of a chain.
type Migration struct {
	ID       string
	Up, Down string
	// Loses says what the down loses, "" when it loses nothing.
	Loses string
	// Checksum is the sha256 of the up and the down.
	Checksum string
}

var (
	filePattern  = regexp.MustCompile(`^(([0-9]{4,})_[a-z0-9_]+)\.(up|down)\.sql$`)
	losesPattern = regexp.MustCompile(`^-- loses-data: *(\S[^\r\n]*?)[ \r]*(\n|$)`)
	lossy        = regexp.MustCompile(`(?i)\b(drop\s+(table|column|schema|materialized|type|database|owned)|truncate|delete\s+from)\b|\bdrop\s+[a-z_"]+\s*[,;]`)
)

// Checksum is the sha256 a migration's up and down are recorded under.
func Checksum(up, down string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%d:%s", len(up), up, len(down), down)
	return hex.EncodeToString(h.Sum(nil))
}

// Load reads a chain from the files of a folder: NNNN_name.up.sql and NNNN_name.down.sql, applied in the order of
// their numbers. Each migration needs both, and each down starts with the line "-- loses-data: no" or
// "-- loses-data: <what is lost>". Any other .sql file is refused, so a misnamed one is not passed over.
func Load(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("migrate: reading the migrations: %w", err)
	}
	byID := map[string]*Migration{}
	numbers := map[uint64]string{}
	order := map[string]uint64{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		m := filePattern.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migrate: %s is not named NNNN_name.up.sql or NNNN_name.down.sql", e.Name())
		}
		n, err := strconv.ParseUint(m[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migrate: the number of %s: %w", e.Name(), err)
		}
		if other, ok := numbers[n]; ok && other != m[1] {
			return nil, fmt.Errorf("migrate: %s and %s have the same number", other, m[1])
		}
		numbers[n], order[m[1]] = m[1], n
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("migrate: reading %s: %w", e.Name(), err)
		}
		if strings.TrimSpace(string(data)) == "" {
			return nil, fmt.Errorf("migrate: %s is empty", e.Name())
		}
		if word := transactionControl(string(data)); word == unclosedBody {
			return nil, fmt.Errorf("migrate: %s holds %s, so the statements after it cannot be checked for a transaction start or end; close it", e.Name(), word)
		} else if word != "" {
			return nil, fmt.Errorf("migrate: %s holds %s; each migration runs inside the tool's transaction and must not end or start one", e.Name(), word)
		}
		if byID[m[1]] == nil {
			byID[m[1]] = &Migration{ID: m[1]}
		}
		if m[3] == "up" {
			byID[m[1]].Up = string(data)
		} else {
			byID[m[1]].Down = string(data)
		}
	}
	var chain []Migration
	for id, m := range byID {
		if m.Up == "" || m.Down == "" {
			return nil, fmt.Errorf("migrate: %s needs both %s.up.sql and %s.down.sql", id, id, id)
		}
		says := losesPattern.FindStringSubmatch(m.Down)
		if says == nil {
			return nil, fmt.Errorf(`migrate: %s.down.sql must start with the line "-- loses-data: no" or "-- loses-data: <what is lost>"`, id)
		}
		if !strings.EqualFold(says[1], "no") {
			m.Loses = says[1]
		} else if lossy.MatchString(m.Down) {
			return nil, fmt.Errorf(`migrate: %s.down.sql says "loses-data: no" but drops, truncates or deletes; say what it loses`, id)
		}
		m.Checksum = Checksum(m.Up, m.Down)
		chain = append(chain, *m)
	}
	sort.Slice(chain, func(i, j int) bool { return order[chain[i].ID] < order[chain[j].ID] })
	return chain, nil
}

// transactionControl returns the first statement that would start or end a transaction. It reads past comments,
// quotes and dollar quotes; the run checks the transaction itself too.
//
// A statement ends at a semicolon outside a CASE expression or a SQL-standard routine body (BEGIN ATOMIC ... END),
// as psql splits them: the semicolons inside such a body do not end the CREATE statement, and its closing END is
// not the END that commits. A word after AS or a dot is a column name, never a CASE or an END. A CASE or BEGIN
// ATOMIC still open at the end of the input returns unclosedBody, since nothing after it was checked.
func transactionControl(s string) string {
	var words []string
	// n counts the words of the statement, depth the CASE expressions and BEGIN ATOMIC bodies open in it, prev is
	// the word before.
	n, depth, beginSeen, prev := 0, 0, false, ""
	check := func() string {
		defer func() { words, n, depth, beginSeen, prev = nil, 0, 0, false, "" }()
		if len(words) == 0 {
			return ""
		}
		switch words[0] {
		case "END":
			return words[0]
		case "COMMIT", "ROLLBACK", "ABORT":
			if words[0] == "ROLLBACK" && len(words) > 1 && words[1] == "TO" {
				return ""
			}
			return words[0]
		case "BEGIN":
			if len(words) == 1 || words[1] == "WORK" || words[1] == "TRANSACTION" || words[1] == "ISOLATION" {
				return words[0]
			}
		case "START", "PREPARE":
			if len(words) > 1 && words[1] == "TRANSACTION" {
				return words[0] + " TRANSACTION"
			}
		}
		return ""
	}
	for i := 0; i < len(s); {
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, "--"):
			i += until(rest, "\n", 2)
		case strings.HasPrefix(rest, "/*"):
			commentDepth, j := 1, 2
			for j < len(rest) && commentDepth > 0 {
				switch {
				case strings.HasPrefix(rest[j:], "/*"):
					commentDepth, j = commentDepth+1, j+2
				case strings.HasPrefix(rest[j:], "*/"):
					commentDepth, j = commentDepth-1, j+2
				default:
					j++
				}
			}
			i += j
		case rest[0] == '\'' || rest[0] == '"':
			escapes := rest[0] == '\'' && i > 0 && (s[i-1] == 'e' || s[i-1] == 'E') && (i == 1 || !isWord(s[i-2]))
			j := 1
			for j < len(rest) && rest[j] != rest[0] {
				if escapes && rest[j] == '\\' {
					j++
				}
				j++
			}
			i += j + 1
		case rest[0] == '$' && dollarTag.MatchString(rest) && (i == 0 || !isWord(s[i-1])):
			tag := dollarTag.FindString(rest)
			i += until(rest, tag, len(tag))
		case rest[0] == ';':
			if depth == 0 {
				if w := check(); w != "" {
					return w
				}
			}
			i++
		case isWord(rest[0]):
			j := 0
			for j < len(rest) && isWord(rest[j]) {
				j++
			}
			w := strings.ToUpper(rest[:j])
			if len(words) < 3 {
				words = append(words, w)
			}
			n++
			label := prev == "AS" || afterDot(s, i)
			switch {
			case label:
			case beginSeen && w == "ATOMIC":
				depth++
			case w == "CASE" && n > 1:
				depth++
			case w == "END" && depth > 0:
				depth--
			}
			// A BEGIN that is not the statement's first word opens a body only as BEGIN ATOMIC.
			beginSeen = w == "BEGIN" && n > 1 && !label
			prev = w
			i += j
		default:
			i++
		}
	}
	if depth > 0 {
		return unclosedBody
	}
	return check()
}

// afterDot says whether the word at s[i] follows a dot, spaces aside: a qualified name such as t.case.
func afterDot(s string, i int) bool {
	for i > 0 && (s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == '\r') {
		i--
	}
	return i > 0 && s[i-1] == '.'
}

// unclosedBody is what transactionControl returns for a CASE or BEGIN ATOMIC that is never closed: every
// statement after it would go unchecked.
const unclosedBody = "a CASE or BEGIN ATOMIC that is never closed"

var dollarTag = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// until returns the length of s up to and with the next end after from, or all of s.
func until(s, end string, from int) int {
	if n := strings.Index(s[from:], end); n >= 0 {
		return from + n + len(end)
	}
	return len(s)
}

// Kind is how a database's chain stands to the carried one.
type Kind string

// The kinds.
const (
	Same   Kind = "same"
	Behind Kind = "behind"
	Ahead  Kind = "ahead"
	Split  Kind = "split"
)

// Comparison is the result of Compare.
type Comparison struct {
	Kind Kind
	// Common is how many migrations both chains start with.
	Common int
	// Reason says why the chains are split.
	Reason string
	// Up holds the carried migrations to apply, Down the applied ones to take back, last first.
	Up, Down []Migration
}

// Compare compares the applied chain with the carried one. When the applied chain starts with the whole carried
// chain the database is ahead, and the downs come from its own records. Anything that fits neither way is a
// split, which is never resolved here.
func Compare(applied, carried []Migration) Comparison {
	c := Comparison{}
	for c.Common < len(applied) && c.Common < len(carried) &&
		applied[c.Common].ID == carried[c.Common].ID && applied[c.Common].Checksum == carried[c.Common].Checksum {
		c.Common++
	}
	for i, a := range applied {
		if Checksum(a.Up, a.Down) != a.Checksum {
			c.Kind, c.Reason = Split, fmt.Sprintf("the recorded SQL of %s (position %d) does not match its recorded checksum: the record was changed", a.ID, i+1)
			return c
		}
	}
	if c.Common < len(applied) && c.Common < len(carried) {
		a, b := applied[c.Common], carried[c.Common]
		c.Kind = Split
		switch {
		case a.ID == b.ID:
			c.Reason = fmt.Sprintf("%s was changed after it was applied (recorded checksum %s, carried %s)", a.ID, a.Checksum, b.Checksum)
		case !contains(carried, a.ID):
			c.Reason = fmt.Sprintf("position %d: the database applied %s, which this tool does not carry, where it carries %s", c.Common+1, a.ID, b.ID)
		default:
			c.Reason = fmt.Sprintf("position %d: the database applied %s where this tool carries %s", c.Common+1, a.ID, b.ID)
		}
		return c
	}
	switch {
	case len(applied) < len(carried):
		c.Kind, c.Up = Behind, carried[c.Common:]
	case len(applied) > len(carried):
		c.Kind = Ahead
		for i := len(applied) - 1; i >= c.Common; i-- {
			c.Down = append(c.Down, applied[i])
		}
	default:
		c.Kind = Same
	}
	return c
}

func contains(chain []Migration, id string) bool {
	for _, m := range chain {
		if m.ID == id {
			return true
		}
	}
	return false
}

// ErrSplit is wrapped by every refusal of a split chain.
var ErrSplit = errors.New("the migration chains are split")
