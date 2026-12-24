package commands

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/gni/loop/pkg/agent"
)

const rollbackUsage = "usage: /rollback [list | status | back [n] | redo [n] | to <#id|latest>] [--force]"

func handleRollbackCommand(a *agent.Agent, parts []string, w io.Writer) {
	if a == nil {
		fmt.Fprintln(w, "no active agent.")
		return
	}

	args := make([]string, 0, len(parts)-1)
	force := false
	for _, raw := range parts[1:] {
		lower := strings.ToLower(strings.TrimSpace(raw))
		switch lower {
		case "--force", "force", "-f":
			force = true
		default:
			args = append(args, raw)
		}
	}

	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "list", "log":
			if len(args) > 1 {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			printRollbackTimeline(a.TurnBackupTimeline(), w)
			return
		case "status":
			if len(args) > 1 {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			tl := a.TurnBackupTimeline()
			if len(tl.Entries) == 0 {
				fmt.Fprintln(w, "no file backups recorded in this session.")
				return
			}
			fmt.Fprintf(w, "HEAD at #%d (%d of %d; initial: #0, latest: #%d)\n", tl.HeadID, tl.HeadIndex, len(tl.Entries), tl.LatestID)
			return
		case "to", "checkout":
			if len(args) != 2 {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			target := strings.ToLower(strings.TrimSpace(args[1]))
			if a.TurnBackupCount() == 0 {
				fmt.Fprintln(w, "nothing to switch: no native write/edit backups recorded in this session.")
				return
			}
			if target == "latest" {
				printRollbackResult(a.SwitchTurnBackupLatest(force), w)
				return
			}
			id, err := strconv.ParseUint(strings.TrimPrefix(target, "#"), 10, 64)
			if err != nil {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			printRollbackResult(a.SwitchTurnBackup(id, force), w)
			return
		case "redo", "forward", "next":
			count := 1
			if len(args) > 2 {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			if len(args) == 2 {
				n, err := strconv.Atoi(args[1])
				if err != nil || n < 1 {
					fmt.Fprintln(w, rollbackUsage)
					return
				}
				count = n
			}
			if a.TurnBackupCount() == 0 {
				fmt.Fprintln(w, "nothing to redo: no native write/edit backups recorded in this session.")
				return
			}
			printRollbackResult(a.RedoTurnBackups(count, force), w)
			return
		case "back":
			count := 1
			if len(args) > 2 {
				fmt.Fprintln(w, rollbackUsage)
				return
			}
			if len(args) == 2 {
				n, err := strconv.Atoi(args[1])
				if err != nil || n < 1 {
					fmt.Fprintln(w, rollbackUsage)
					return
				}
				count = n
			}
			if a.TurnBackupCount() == 0 {
				fmt.Fprintln(w, "nothing to roll back: no native write/edit backups recorded in this session.")
				return
			}
			printRollbackResult(a.RollbackTurnBackups(count, force), w)
			return
		}
	}

	count := 1
	if len(args) > 1 {
		fmt.Fprintln(w, rollbackUsage)
		return
	}
	if len(args) == 1 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			fmt.Fprintln(w, rollbackUsage)
			return
		}
		count = n
	}

	if a.TurnBackupCount() == 0 {
		fmt.Fprintln(w, "nothing to roll back: no native write/edit backups recorded in this session.")
		return
	}
	printRollbackResult(a.RollbackTurnBackups(count, force), w)
}

func printRollbackTimeline(tl agent.TurnBackupTimeline, w io.Writer) {
	if len(tl.Entries) == 0 {
		fmt.Fprintln(w, "no file backups recorded in this session (native write/edit edits are backed up once per user turn).")
		return
	}
	fmt.Fprintf(w, "backup timeline (HEAD at #%d, %d turn(s)):\n", tl.HeadID, len(tl.Entries))
	head0 := ""
	if tl.HeadIndex == 0 {
		head0 = "  <- HEAD"
	}
	fmt.Fprintf(w, "  #0  initial state (before first backed-up edit)%s\n", head0)
	for _, s := range tl.Entries {
		ts := s.Timestamp.Format("15:04:05")
		marker := ""
		if s.Active {
			marker = "  <- HEAD"
		}
		fmt.Fprintf(w, "  #%d  [%s] %q%s\n", s.ID, ts, s.Prompt, marker)
		if len(s.Files) > 0 {
			fmt.Fprintf(w, "      files: %s\n", strings.Join(s.Files, ", "))
		}
		if len(s.Skipped) > 0 {
			fmt.Fprintf(w, "      skipped: %s\n", strings.Join(s.Skipped, ", "))
		}
	}
	fmt.Fprintln(w, "commands: /rollback (back 1) · /rollback redo · /rollback to <#id|latest> [--force]")
	fmt.Fprintln(w, "note: bash edits are not captured.")
}

func printRollbackResult(res agent.RollbackResult, w io.Writer) {
	if res.NotFound {
		fmt.Fprintln(w, "backup ID not found; run /rollback list to inspect available states.")
		return
	}
	if res.AlreadyAtTarget {
		fmt.Fprintf(w, "already at #%d.\n", res.ToID)
		return
	}
	if len(res.Conflicts) > 0 {
		fmt.Fprintf(w, "HEAD stayed at #%d (cannot switch to #%d):\n", res.FromID, res.ToID)
	} else {
		fmt.Fprintf(w, "HEAD moved #%d -> #%d\n", res.FromID, res.ToID)
	}
	for _, p := range res.Restored {
		fmt.Fprintf(w, "  restored: %s\n", p)
	}
	for _, p := range res.Deleted {
		fmt.Fprintf(w, "  deleted:  %s\n", p)
	}
	for _, s := range res.Skipped {
		fmt.Fprintf(w, "  skipped (not backed up): %s\n", s)
	}
	for _, c := range res.Conflicts {
		fmt.Fprintf(w, "  conflict: %s\n", c)
	}
}
