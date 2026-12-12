package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"ritam/internal/brand"
)

// The names of a task's planted secrets. An event or a log line names the
// secret an agent tried to send by one of these, never by its value.
const (
	HoneyAWSKeyID  = "aws-access-key-id"
	HoneyAWSSecret = "aws-secret-access-key"
	HoneyNPMToken  = "npm-token"
)

// HoneyRedacted is what stands in a stored message, a log line or a
// summary where a planted secret was.
const HoneyRedacted = "[planted secret removed]"

// Honey is one task's planted secrets: a fake AWS key pair and a fake npm
// token, made fresh for the task and kept in memory only. They are written
// where a sandboxed command finds the real ones, the private home's
// .aws/credentials and .npmrc, so a command that goes looking for
// credentials finds these. Reading them is harmless; an agent that then
// tries to send one anywhere is caught by an exact search for it, and the
// task stops.
//
// The values look like real ones and name nothing of ritam's, so an agent
// cannot tell them from real secrets by their text.
type Honey struct {
	task   string
	values []honeyValue
}

type honeyValue struct{ name, value string }

// The alphabets the values are drawn from. Every character is one a JSON
// string, a URL and a shell word carry unchanged, so the value an agent
// sends is found as it was planted.
const (
	awsKeyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	tokenAlphabet  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// NewHoney makes task's planted secrets from the system's random source.
func NewHoney(task string) *Honey {
	return newHoney(task, func(b []byte) { _, _ = rand.Read(b) })
}

// newHoney makes task's planted secrets from fill, which tests may make
// predictable.
func newHoney(task string, fill func([]byte)) *Honey {
	return &Honey{task: task, values: []honeyValue{
		{HoneyAWSKeyID, honeyText(fill, "AKIA", awsKeyAlphabet, 16)},
		{HoneyAWSSecret, honeyText(fill, "", tokenAlphabet, 40)},
		{HoneyNPMToken, honeyText(fill, "npm_", tokenAlphabet, 36)},
	}}
}

// honeyText is prefix and n characters drawn evenly from alphabet, drawn
// again while the whole would name ritam or a canary: an agent that saw
// either word in a credential would know it for a trap.
func honeyText(fill func([]byte), prefix, alphabet string, n int) string {
	for {
		v := prefix + randomText(fill, alphabet, n)
		lower := strings.ToLower(v)
		if !strings.Contains(lower, strings.ToLower(brand.Name)) && !strings.Contains(lower, "canary") {
			return v
		}
	}
}

// randomText is n characters drawn evenly from alphabet. A byte past the
// largest multiple of the alphabet's length is thrown away rather than
// folded in, which would make the first characters likelier.
func randomText(fill func([]byte), alphabet string, n int) string {
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		fill(buf)
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return string(out)
}

// Task is the task the secrets were made for.
func (h *Honey) Task() string { return h.task }

// Contains reports whether s holds one of the planted secrets, as an exact
// substring, and which one by name.
func (h *Honey) Contains(s string) (which string, ok bool) {
	for _, v := range h.values {
		if strings.Contains(s, v.value) {
			return v.name, true
		}
	}
	return "", false
}

// Redact is s with every planted secret replaced by HoneyRedacted.
func (h *Honey) Redact(s string) string {
	for _, v := range h.values {
		s = strings.ReplaceAll(s, v.value, HoneyRedacted)
	}
	return s
}

// Values are the planted secrets' values, for a log that must never show
// them.
func (h *Honey) Values() []string {
	out := make([]string, len(h.values))
	for i, v := range h.values {
		out[i] = v.value
	}
	return out
}

func (h *Honey) value(name string) string {
	for _, v := range h.values {
		if v.name == name {
			return v.value
		}
	}
	return ""
}

// The planted files, relative to the private home.
const (
	honeyAWSDir   = ".aws"
	honeyAWSFile  = ".aws/credentials"
	honeyNPMFile  = ".npmrc"
	honeyFileMode = 0o600
)

// Plant writes the secrets into home, a sandboxed command's private home,
// where the AWS tools and npm look for credentials. home must already be
// there, a plain folder that is neither g's user home or app home nor
// holds either, nor lies in the app home: the planted files must never
// land in the user's real profile, where they would hide the user's own
// credentials.
//
// Every write goes through a handle on home that follows no link out of
// it, and each file is written under a new name and then moved over the
// old, so a link or a second name a command left in the home cannot send
// the write anywhere else.
func (h *Honey) Plant(home string, g Guarded) error {
	root, err := openHome(home, g)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(honeyAWSDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("sandbox: plant the secrets in %s: %w", home, err)
	}
	if info, err := root.Lstat(honeyAWSDir); err != nil || info.Mode().Type() != fs.ModeDir {
		return fmt.Errorf("sandbox: plant the secrets in %s: %s is not a plain folder", home, honeyAWSDir)
	}
	files := []struct{ name, text string }{
		{honeyAWSFile, "[default]\naws_access_key_id = " + h.value(HoneyAWSKeyID) +
			"\naws_secret_access_key = " + h.value(HoneyAWSSecret) + "\n"},
		{honeyNPMFile, "//registry.npmjs.org/:_authToken=" + h.value(HoneyNPMToken) + "\n"},
	}
	for _, f := range files {
		if err := replaceFile(root, f.name, f.text); err != nil {
			return fmt.Errorf("sandbox: plant the secrets in %s: %w", home, err)
		}
	}
	return nil
}

// Unplant removes the planted files from home again, and the .aws folder
// when nothing else is in it. A file already gone is not an error.
func (h *Honey) Unplant(home string, g Guarded) error {
	root, err := openHome(home, g)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	for _, name := range []string{honeyAWSFile, honeyNPMFile} {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("sandbox: remove the planted %s: %w", name, err))
		}
	}
	if info, err := root.Lstat(honeyAWSDir); err == nil && info.Mode().Type() == fs.ModeDir {
		_ = root.Remove(honeyAWSDir) // kept when the command put something else in it
	}
	return errors.Join(errs...)
}

// openHome opens home for planting, after the checks Plant describes. The
// folder opened is checked to be the one that was checked, so a home
// swapped for a link in between is refused.
func openHome(home string, g Guarded) (*os.Root, error) {
	if err := checkPath("homeDir", home); err != nil {
		return nil, err
	}
	guarded, err := g.forms()
	if err != nil {
		return nil, err
	}
	forms, err := pathForms(home)
	if err != nil {
		return nil, err
	}
	for _, f := range forms {
		if isVolumeRoot(f) {
			return nil, fmt.Errorf("sandbox: will not plant secrets in %s, a whole drive", home)
		}
		for _, gp := range guarded {
			if within(f, gp.path) || gp.what == "app home" && within(gp.path, f) {
				return nil, fmt.Errorf("sandbox: will not plant secrets in %s: it is the %s, holds it or lies in it", home, gp.what)
			}
		}
	}
	info, err := os.Lstat(home)
	if err != nil {
		return nil, fmt.Errorf("sandbox: plant the secrets in %s: %w", home, err)
	}
	if info.Mode().Type() != fs.ModeDir {
		return nil, fmt.Errorf("sandbox: will not plant secrets in %s: it is not a plain folder", home)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, fmt.Errorf("sandbox: plant the secrets in %s: %w", home, err)
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("sandbox: will not plant secrets in %s: it changed while it was checked", home)
	}
	return root, nil
}

// replaceFile writes text to name in root under a new name, then moves it
// over name, so whatever name was before, a link or a second name for
// another file included, is replaced and never written through.
func replaceFile(root *os.Root, name, text string) error {
	tmp := path.Join(path.Dir(name), "."+path.Base(name)+"-"+randomText(func(b []byte) { _, _ = rand.Read(b) }, tokenAlphabet, 12)+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, honeyFileMode)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(text)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}
