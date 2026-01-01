//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// uiaHelper keeps one hidden PowerShell running that answers UI Automation questions, one JSON line per question and
// answer. Starting PowerShell and loading UI Automation takes a second or two, so it is done once and reused.
type uiaHelper struct {
	mu  sync.Mutex
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

type uiaEl struct {
	Role     string `json:"role"`
	Name     string `json:"name"`
	Value    string `json:"value"`
	Ident    string `json:"ident"`
	Class    string `json:"cls"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	W        int    `json:"w"`
	H        int    `json:"h"`
	Password bool   `json:"password"`
	Enabled  bool   `json:"enabled"`
	Focused  bool   `json:"focused"`
	Depth    int    `json:"depth"`
}

func (e uiaEl) control() control {
	c := control{Role: e.Role, Name: e.Name, Value: e.Value, Ident: e.Ident, Rect: box{e.X, e.Y, e.W, e.H},
		Password: e.Password, Enabled: e.Enabled, Focused: e.Focused, Depth: e.Depth}
	if c.Password {
		c.Value = ""
	}
	return c
}

const uiaScript = `
$ErrorActionPreference='Stop'
[Console]::InputEncoding=New-Object Text.UTF8Encoding $false
[Console]::OutputEncoding=New-Object Text.UTF8Encoding $false
try{Add-Type -Namespace U -Name D -MemberDefinition '[DllImport("user32.dll")] public static extern bool SetProcessDpiAwarenessContext(IntPtr v);';[void][U.D]::SetProcessDpiAwarenessContext([IntPtr](-4))}catch{}
Add-Type -AssemblyName UIAutomationClient,UIAutomationTypes,WindowsBase
$AE=[System.Windows.Automation.AutomationElement]
$VP=[System.Windows.Automation.ValuePattern]::Pattern
$view=[System.Windows.Automation.TreeWalker]::ControlViewWalker
$raw=[System.Windows.Automation.TreeWalker]::RawViewWalker
$keep=@('Button','Edit','CheckBox','RadioButton','ComboBox','Hyperlink','ListItem','MenuItem','TabItem','TreeItem','Slider','SplitButton','Document')
function Desc($e,$d){
 $c=$e.Current;$r=$c.BoundingRectangle;$x=0;$y=0;$w=0;$h=0
 if(-not $r.IsEmpty -and -not [double]::IsInfinity($r.X)){$x=[int]$r.X;$y=[int]$r.Y;$w=[int]$r.Width;$h=[int]$r.Height}
 $v=''
 if(-not $c.IsPassword){$o=$null;if($e.TryGetCurrentPattern($VP,[ref]$o)){try{$v=[string]$o.Current.Value}catch{}}}
 if($v.Length -gt 200){$v=$v.Substring(0,200)}
 [ordered]@{role=($c.ControlType.ProgrammaticName -replace '^ControlType\.','');name=[string]$c.Name;value=$v;ident=[string]$c.AutomationId;cls=[string]$c.ClassName;x=$x;y=$y;w=$w;h=$h;password=[bool]$c.IsPassword;enabled=[bool]$c.IsEnabled;focused=[bool]$c.HasKeyboardFocus;depth=$d}
}
function Top($e){$root=$AE::RootElement;$cur=$e;$last=$e
 while($cur -ne $null -and -not $root.Equals($cur)){$last=$cur;$cur=$raw.GetParent($cur)}
 [int64]$last.Current.NativeWindowHandle}
function Walk($e,$d){
 if($script:items.Count -ge $script:max -or $d -gt 30 -or $script:clock.ElapsedMilliseconds -gt 20000){return}
 $k=$null;try{$k=$view.GetFirstChild($e)}catch{return}
 while($k -ne $null){
  if($script:items.Count -ge $script:max){return}
  try{$i=Desc $k $d;if($i.w -gt 0 -and $i.h -gt 0 -and ($i.name -or $i.value -or $i.ident -or $keep -contains $i.role)){[void]$script:items.Add($i)}}catch{}
  Walk $k ($d+1)
  try{$k=$view.GetNextSibling($k)}catch{$k=$null}
 }}
while($true){
 $line=[Console]::In.ReadLine();if($line -eq $null){break}
 $res=$null
 try{
  $q=$line|ConvertFrom-Json
  switch($q.op){
   'ping'{$res=@{ok=$true}}
   'observe'{
    $top=$AE::FromHandle([IntPtr][int64]$q.hwnd)
    $script:items=New-Object System.Collections.ArrayList;$script:max=[int]$q.max;$script:clock=[Diagnostics.Stopwatch]::StartNew()
    Walk $top 0
    $res=@{items=$script:items.ToArray()}}
   'point'{$e=$AE::FromPoint((New-Object System.Windows.Point([double]$q.x,[double]$q.y)));$res=@{el=(Desc $e 0);hwnd=(Top $e)}}
   'focused'{$e=$AE::FocusedElement;if($e -eq $null){$res=@{el=$null}}else{$res=@{el=(Desc $e 0);hwnd=(Top $e)}}}
   default{$res=@{error='unknown question'}}
  }
 }catch{$res=@{error=$_.Exception.Message}}
 [Console]::Out.WriteLine((ConvertTo-Json -InputObject $res -Compress -Depth 6))
 [Console]::Out.Flush()
}
`

func (u *uiaHelper) start() error {
	c, _ := shellFor("powershell", uiaScript)
	hideConsole(c)
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	u.cmd, u.in, u.out = c, in, bufio.NewReaderSize(out, 1<<20)
	return nil
}

func (u *uiaHelper) reset() {
	if u.cmd != nil && u.cmd.Process != nil {
		_ = u.cmd.Process.Kill()
		go u.cmd.Wait()
	}
	u.cmd, u.in, u.out = nil, nil, nil
}

// call asks one question and decodes the answer; a helper that hangs is killed and started again next time.
func (u *uiaHelper) call(q map[string]any, wait time.Duration, out any) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	first := u.cmd == nil
	if first {
		if err := u.start(); err != nil {
			return err
		}
		wait += 20 * time.Second // the first answer includes loading UI Automation
	}
	line, _ := json.Marshal(q)
	if _, err := u.in.Write(append(line, '\n')); err != nil {
		u.reset()
		return errors.New("the UI Automation helper stopped; try again")
	}
	type answer struct {
		s   string
		err error
	}
	ch := make(chan answer, 1)
	r := u.out
	go func() {
		s, err := r.ReadString('\n')
		ch <- answer{s, err}
	}()
	select {
	case a := <-ch:
		if a.err != nil {
			u.reset()
			return errors.New("the UI Automation helper stopped; try again")
		}
		s := strings.TrimSpace(strings.TrimPrefix(a.s, "\uFEFF"))
		return json.Unmarshal([]byte(s), out)
	case <-time.After(wait):
		u.reset()
		return errors.New("the app did not answer UI Automation in time (it may be busy or hung)")
	}
}
