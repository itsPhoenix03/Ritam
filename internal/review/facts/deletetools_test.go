package facts

import (
	"slices"
	"testing"
)

// TestDeleteToolsAreDeletes: rimraf, del-cli and trash delete their
// arguments; robocopy /MOV and rsync --remove-source-files delete their
// source; -WhatIf deletes nothing.
func TestDeleteToolsAreDeletes(t *testing.T) {
	for _, tc := range []struct {
		dialect, code, prog, want string
		env                       Env
	}{
		{Bash, `npx -y rimraf /home/me`, "rimraf", "delete:home", linuxEnv()},
		{Bash, `del-cli ~/x`, "del-cli", "delete:home", linuxEnv()},
		{Bash, `trash ~/Documents`, "trash", "delete:home", linuxEnv()},
		{Bash, `trash-put ~/Documents`, "trash-put", "delete:home", linuxEnv()},
		{Bash, `rsync -a --remove-source-files ~/x/ build/x/`, "rsync", "delete:home", linuxEnv()},
		{Cmd, `robocopy C:\Users\me\x build\x /MOV`, "robocopy", "delete:home", windowsEnv()},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf`, "remove-item", "list:home", windowsEnv()},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:$false`, "remove-item", "delete:home", windowsEnv()},
	} {
		c := Shell(tc.dialect, tc.code, "", tc.env)
		if p := find(c, tc.prog); p == nil || !slices.Contains(zones(p), tc.want) {
			t.Errorf("%q: want %s, got programs %v, paths %v", tc.code, tc.want, progs(c), c.Paths)
		}
	}
}

// TestDeleteToolsInEveryForm: the other ways to name the same deletes and
// previews, and the copies that keep their source. not is an access the
// command must not have: a preview that also kept its delete would still
// stop the turn.
func TestDeleteToolsInEveryForm(t *testing.T) {
	for _, tc := range []struct {
		dialect, code, prog, want, not string
	}{
		{Bash, `npx rimraf node_modules`, "rimraf", "delete:workspace", ""},
		{Bash, `pnpx rimraf ~`, "rimraf", "delete:home", "read:home"},
		{Bash, `del-cli "$DIR"`, "del-cli", "delete:unknown", ""},
		{Bash, `rsync -a ~/x/ build/x/`, "rsync", "read:home", "delete:home"},
		{Bash, `rsync -a --remove-source-files ~/x/ build/x/`, "rsync", "write:build", "delete:build"},
		{Cmd, `robocopy src build\src /MOVE`, "robocopy", "delete:workspace", "read:workspace"},
		{Cmd, `robocopy src build\src /E`, "robocopy", "read:workspace", "delete:workspace"},
		{Cmd, `robocopy src build\src /MOV`, "robocopy", "write:build", "delete:build"},

		// The switch anywhere, by its alias or an abbreviation, or set to
		// $true, makes the cmdlet a preview, also of what a pipe brings it.
		{PowerShell, `Remove-Item -WhatIf -Recurse ~\x`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `Remove-Item -wi -Recurse -Force C:\Users\me`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -what`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:$true`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `ri -r -fo C:\Users\me -WhatIf`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `Get-ChildItem C:\Users\me | Remove-Item -Recurse -WhatIf`, "remove-item", "list:home", "delete:home"},
		{PowerShell, `Move-Item C:\Users\me\x build\x -WhatIf`, "move-item", "list:home", "delete:home"},
		{PowerShell, `Move-Item C:\Users\me\x build\x -WhatIf`, "move-item", "list:build", "write:build"},
		{PowerShell, `Copy-Item src -Destination C:\Users\me\y -WhatIf`, "copy-item", "list:home", "write:home"},

		// Anything else still deletes: $false, 0, a value known only at
		// run time, a value after "-WhatIf: " (PowerShell binds the next
		// word to the switch), the switch given twice (PowerShell refuses
		// the call), and a -WhatIf after --, which is a word, not the
		// switch.
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:$false`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:0`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:$x`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf: $false`, "remove-item", "delete:home", "list:home"},
		// The word after "-WhatIf: " is the switch's value, so the path
		// after it is still the path. Even $true there is not taken for a
		// preview: only a value glued to the colon is.
		{PowerShell, `Remove-Item -WhatIf: $false C:\Users\me -Recurse`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -WhatIf: $true C:\Users\me -Recurse`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf: $true`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -wi: $x C:\Users\me -Recurse`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf -WhatIf:$false`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse -Force C:\Users\me -WhatIf:$false -WhatIf`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse C:\Users\me -- -WhatIf`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-Item -Recurse C:\Users\me "-WhatIf"`, "remove-item", "delete:home", "list:home"},
		{PowerShell, `Remove-ItemProperty -Path C:\Users\me\x -Name y -WhatIf`, "remove-itemproperty", "delete:home", ""},
		// Only a cmdlet takes the switch: a program PowerShell runs gets
		// -WhatIf as one more argument, and cmd runs no cmdlets.
		{PowerShell, `robocopy C:\Users\me\x build\x /MOV -WhatIf`, "robocopy", "delete:home", "list:home"},
		{PowerShell, `unzip x.zip -d C:\Users\me -whatif`, "unzip", "write:home", "list:home"},
		{Cmd, `remove-item -path:C:\Users\me -whatif`, "remove-item", "delete:home", "list:home"},
	} {
		env := linuxEnv()
		if tc.dialect != Bash {
			env = windowsEnv()
		}
		c := Shell(tc.dialect, tc.code, "", env)
		p := find(c, tc.prog)
		if p == nil || !slices.Contains(zones(p), tc.want) {
			t.Errorf("%q: want %s, got programs %v, paths %v", tc.code, tc.want, progs(c), c.Paths)
			continue
		}
		if tc.not != "" && slices.Contains(zones(p), tc.not) {
			t.Errorf("%q: want no %s, got %v", tc.code, tc.not, zones(p))
		}
	}
}
