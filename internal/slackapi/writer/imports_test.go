package writer_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Only the MCP tools and the command line may reach the writing methods; the
// watch never writes (architecture §5.1). go list sees every package the
// module has now and later, so a watch package added in a later phase is
// held to this too.
func TestOnlyToolsAndCmdImportTheWriter(t *testing.T) {
	const mod = "github.com/nlink-jp/slack-bot-mcp"
	out, err := exec.Command("go", "list", "-f", `{{.ImportPath}} {{join .Deps " "}}`, mod+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	allowed := map[string]bool{
		mod:                               true, // main
		mod + "/cmd":                      true,
		mod + "/internal/tools":           true,
		mod + "/internal/slackapi/writer": true,
	}
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		seen++
		pkg := fields[0]
		for _, dep := range fields[1:] {
			if dep == mod+"/internal/slackapi/writer" && !allowed[pkg] {
				t.Errorf("%s imports the writing client", pkg)
			}
		}
	}
	if seen < 8 {
		t.Fatalf("go list saw %d packages; the test is watching too little", seen)
	}
}
