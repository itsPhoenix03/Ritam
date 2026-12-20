# PowerShell's own parser for ritam's review, run as one long-lived helper.
# ritam writes one request per line on standard input,
#   {"id":N,"script":"..."}
# with every character outside printable ASCII written as \uXXXX, so no
# newline, NUL or code page can split or change a request. The reply is one
# line too: the commands the syntax tree holds, its parse errors, or why it
# could not be read.
#
# The text is only ever handed to Parser::ParseInput, which builds a syntax
# tree and runs nothing. This script never runs, dot-sources or invokes it,
# uses no cmdlet (so no module is loaded), and reads and writes the raw
# streams, so the console's code page plays no part.

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$utf8 = [System.Text.UTF8Encoding]::new($false)
$in = [System.IO.StreamReader]::new([Console]::OpenStandardInput(), $utf8, $false, 65536)
$out = [System.IO.StreamWriter]::new([Console]::OpenStandardOutput(), $utf8, 65536)
$out.NewLine = "`n"

# Bounds on a reply: an element's text is cut at maxText, and no command is
# added once the reply holds maxCommands or maxReply characters. A cut reply
# says so; what it holds is still right.
$maxText = 4096
$maxCommands = 2000
$maxReply = 4MB

$request = [regex]::new('^\{"id":([0-9]{1,15}),"script":"(.*)"\}$')
$unsafe = [regex]::new('[^\x20-\x7e]')
$escape = [System.Text.RegularExpressions.MatchEvaluator] { param($m) '\u{0:x4}' -f [int][char]$m.Value }

# J writes a string as JSON, in printable ASCII. Its parameter is untyped:
# a [string] one would turn $null into "".
function J($s) {
    if ($null -eq $s) { return 'null' }
    $s = ([string]$s).Replace('\', '\\').Replace('"', '\"')
    if ($unsafe.IsMatch($s)) { $s = $unsafe.Replace($s, $escape) }
    '"' + $s + '"'
}

# T is an element's text, cut at maxText.
function T($ast) {
    $t = $ast.Extent.Text
    if ($t.Length -gt $maxText) { return (J $t.Substring(0, $maxText)) + ',"cut":true' }
    J $t
}

# E describes one element of a command: its kind, its text as written, and
# what PowerShell itself made of it.
function E($el) {
    if ($el -is [System.Management.Automation.Language.CommandParameterAst]) {
        # glued: the argument follows the colon with no blank, as one word.
        $arg = 'null'
        $glued = 'false'
        if ($null -ne $el.Argument) {
            $arg = E $el.Argument
            if ($el.Argument.Extent.StartOffset -eq $el.ErrorPosition.EndOffset) { $glued = 'true' }
        }
        return '{"kind":"param","text":' + (J $el.ErrorPosition.Text) + ',"param":' + (J $el.ParameterName) + ',"arg":' + $arg + ',"glued":' + $glued + '}'
    }
    if ($el -is [System.Management.Automation.Language.StringConstantExpressionAst]) {
        return '{"kind":"string","text":' + (T $el) + ',"value":' + (J $el.Value) + ',"quote":' + (J $el.StringConstantType.ToString()) + '}'
    }
    if ($el -is [System.Management.Automation.Language.ExpandableStringExpressionAst]) {
        return '{"kind":"expandable","text":' + (T $el) + ',"quote":' + (J $el.StringConstantType.ToString()) + '}'
    }
    if ($el -is [System.Management.Automation.Language.ConstantExpressionAst]) {
        return '{"kind":"constant","text":' + (T $el) + '}'
    }
    if ($el -is [System.Management.Automation.Language.VariableExpressionAst]) {
        return '{"kind":"variable","text":' + (T $el) + ',"splatted":' + $(if ($el.Splatted) { 'true' } else { 'false' }) + '}'
    }
    if ($el -is [System.Management.Automation.Language.ArrayLiteralAst]) {
        $items = foreach ($x in $el.Elements) { E $x }
        return '{"kind":"array","text":' + (T $el) + ',"items":[' + ($items -join ',') + ']}'
    }
    if ($el -is [System.Management.Automation.Language.ScriptBlockExpressionAst]) {
        return '{"kind":"block","text":' + (T $el) + '}'
    }
    '{"kind":"other","text":' + (T $el) + '}'
}

# N is the name of a pipeline element that is a command, "" for any other.
function N($el) {
    if ($el -is [System.Management.Automation.Language.CommandAst]) {
        $n = $el.GetCommandName()
        if ($null -ne $n) { return $n }
    }
    ''
}

# C describes one command, or one expression statement that redirects its
# output to a file ("expr"), with its neighbours in its pipeline.
function C($node) {
    $parts = [System.Collections.Generic.List[string]]::new()
    if ($node -is [System.Management.Automation.Language.CommandAst]) {
        $op = ''
        if ($node.InvocationOperator -eq 'Ampersand') { $op = '&' }
        elseif ($node.InvocationOperator -eq 'Dot') { $op = '.' }
        $els = $node.CommandElements
        $parts.Add('"text":' + (T $node))
        $parts.Add('"name":' + (J $node.GetCommandName()))
        $parts.Add('"op":' + (J $op))
        $parts.Add('"head":' + (E $els[0]))
        $list = for ($i = 1; $i -lt $els.Count; $i++) { E $els[$i] }
        $parts.Add('"args":[' + ($list -join ',') + ']')
    } else {
        $parts.Add('"text":' + (T $node))
        $parts.Add('"expr":true')
    }
    $redirects = foreach ($r in $node.Redirections) {
        if ($r -is [System.Management.Automation.Language.FileRedirectionAst]) {
            '{"append":' + $(if ($r.Append) { 'true' } else { 'false' }) + ',"target":' + (E $r.Location) + '}'
        }
    }
    $parts.Add('"redirects":[' + ($redirects -join ',') + ']')
    $pipe = $node.Parent
    if ($pipe -is [System.Management.Automation.Language.PipelineAst]) {
        $at = $pipe.PipelineElements.IndexOf($node)
        if ($at -gt 0) { $parts.Add('"from":' + (J (N $pipe.PipelineElements[$at - 1])) + ',"piped":true') }
        if ($at -ge 0 -and $at + 1 -lt $pipe.PipelineElements.Count) { $parts.Add('"to":' + (J (N $pipe.PipelineElements[$at + 1]))) }
    }
    '{' + ($parts -join ',') + '}'
}

$isCommand = { param($n) $n -is [System.Management.Automation.Language.CommandBaseAst] }

# Read parses one script and describes it, without the id.
function Read([string]$script) {
    $tokens = $null
    $errors = $null
    $ast = [System.Management.Automation.Language.Parser]::ParseInput($script, [ref]$tokens, [ref]$errors)
    $sb = [System.Text.StringBuilder]::new()
    [void]$sb.Append('"commands":[')
    $n = 0
    $cut = $false
    foreach ($node in $ast.FindAll($isCommand, $true)) {
        if ($node -is [System.Management.Automation.Language.CommandExpressionAst]) {
            $files = foreach ($r in $node.Redirections) { if ($r -is [System.Management.Automation.Language.FileRedirectionAst]) { $r } }
            if ($null -eq $files) { continue }
        } elseif ($node -isnot [System.Management.Automation.Language.CommandAst]) {
            continue
        }
        if ($n -ge $maxCommands -or $sb.Length -ge $maxReply) { $cut = $true; break }
        if ($n -gt 0) { [void]$sb.Append(',') }
        [void]$sb.Append((C $node))
        $n++
    }
    [void]$sb.Append('],"errors":[')
    $first = $true
    foreach ($e in $errors) {
        if (-not $first) { [void]$sb.Append(',') }
        [void]$sb.Append((J ($e.ErrorId + ': ' + $e.Message)))
        $first = $false
    }
    [void]$sb.Append('],"cut":' + $(if ($cut) { 'true' } else { 'false' }))
    $sb.ToString()
}

# The first parse loads and compiles what every later one needs, so it is
# made before the helper says it is ready.
$null = Read 'Get-ChildItem -Path . -Recurse | Where-Object { $_.Name -like "x*" } | Remove-Item -WhatIf:$true -Path: a,b > out.txt; & $x "c$d" @e 1 (f) ''g'''
$out.WriteLine('{"ready":true,"version":' + (J $PSVersionTable.PSVersion.ToString()) + '}')
$out.Flush()

while ($true) {
    $line = $in.ReadLine()
    if ($null -eq $line) { break }
    $m = $request.Match($line)
    if (-not $m.Success) {
        $out.WriteLine('{"id":0,"error":"the request is not one line of {\"id\":N,\"script\":\"...\"}"}')
        $out.Flush()
        continue
    }
    $id = $m.Groups[1].Value
    try {
        $reply = Read ([regex]::Unescape($m.Groups[2].Value))
        $out.WriteLine('{"id":' + $id + ',' + $reply + '}')
    } catch {
        $out.WriteLine('{"id":' + $id + ',"error":' + (J $_.Exception.Message) + '}')
    }
    $out.Flush()
}
