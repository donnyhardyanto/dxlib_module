package migrate

import (
	"fmt"
	"strings"
	"time"
)

// Report is the text a person, or an assistant they ask, resolves a split from. It holds both chains, where they
// part, the SQL of each differing migration and what is needed to continue. The SQL may hold seed values, so
// keep the file private.
func Report(database, environment string, applied, carried []Migration, c Comparison, at time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Split migration chains: %s\n\n", database)
	fmt.Fprintf(&b, "- Environment: %s\n- Written at: %s\n- Reason: %s\n- Split point: after %d common migration(s)", environment, at.UTC().Format(time.RFC3339), c.Reason, c.Common)
	if c.Common > 0 && c.Common <= len(carried) {
		fmt.Fprintf(&b, ", the last being `%s`", carried[c.Common-1].ID)
	}
	b.WriteString("\n- Nothing was changed.\n")
	list := func(title string, chain []Migration) {
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		if len(chain) == 0 {
			b.WriteString("(none)\n")
		}
		for i, m := range chain {
			mark := ""
			if i >= c.Common {
				mark = " (differs)"
			} else if Checksum(m.Up, m.Down) != m.Checksum {
				mark = " (its SQL does not match its checksum)"
			}
			fmt.Fprintf(&b, "%d. `%s` %s%s\n", i+1, m.ID, m.Checksum, mark)
		}
	}
	list("Chain the database records", applied)
	list("Chain this tool carries", carried)
	detail := func(title string, chain []Migration) {
		for i, m := range chain {
			if i < c.Common && Checksum(m.Up, m.Down) == m.Checksum {
				continue
			}
			fmt.Fprintf(&b, "\n## %s: `%s` (position %d)\n\nChecksum: %s; the SQL below gives %s\n", title, m.ID, i+1, m.Checksum, Checksum(m.Up, m.Down))
			for _, part := range []struct{ name, sql string }{{"Up", m.Up}, {"Down", m.Down}} {
				fence := "```"
				for strings.Contains(part.sql, fence) {
					fence += "`"
				}
				fmt.Fprintf(&b, "\n%s:\n\n%ssql\n%s\n%s\n", part.name, fence, strings.TrimRight(part.sql, "\n"), fence)
			}
		}
	}
	detail("Applied in the database", applied)
	detail("Carried by this tool", carried)
	b.WriteString(`
## What is needed to continue

1. Find the release or branch each differing migration comes from, and which chain is the right one.
2. If the database's chain is right, run the release that carries it.
3. If this tool's chain is right, work out, on a copy of the database, how to bring it there without losing data
   that matters: the recorded downs above, last first, are the starting point, not the answer. A person reviews
   and runs the result.
4. A migration that was edited after it was applied goes back to its applied text; the change becomes a new
   migration.
5. Never edit the recorded chain (` + "`dxlib_reset.migration_chain`" + `) to make the two agree without changing the
   database to match.
6. Run the tool again with --plan: it goes on only when the chains agree, or one is the start of the other.
`)
	return b.String()
}
