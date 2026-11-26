package fsops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type TextEdit struct {
	Old        string `json:"old"`
	New        string `json:"new"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

type WriteParams struct {
	Path    string     `json:"path"`
	Content *string    `json:"content,omitempty"`
	Old     string     `json:"old,omitempty"`
	New     *string    `json:"new,omitempty"`
	Edits   []TextEdit `json:"edits,omitempty"`
	Start   int        `json:"start,omitempty"`
	End     int        `json:"end,omitempty"`
	Append  bool       `json:"append,omitempty"`
	DryRun  bool       `json:"dry_run,omitempty"`
}

type ManageParams struct {
	Op        string   `json:"op"` // mkdir | mv | cp | rm | git | pwd | cd
	Path      string   `json:"path,omitempty"`
	Dest      string   `json:"dest,omitempty"`
	Recursive bool     `json:"recursive,omitempty"`
	Overwrite bool     `json:"overwrite,omitempty"`
	Args      []string `json:"args,omitempty"`
}

func (s *Service) PreviewWrite(p WriteParams) (string, string, string, error) {
	resolved, _, err := s.store.ResolvePath(p.Path)
	if err != nil {
		return p.Path, "", "", err
	}
	if err := s.store.AssertWritable(resolved); err != nil {
		return p.Path, "", "", err
	}
	rel := s.store.RelOf(resolved)
	oldText, err := s.readExistingText(resolved)
	if err != nil {
		return rel, "", "", err
	}
	newText, summary, err := computeNewText(rel, oldText, p)
	if err != nil {
		return rel, "", "", err
	}
	diff := UnifiedDiff("a/"+rel, "b/"+rel, oldText, newText)
	if diff == "" {
		diff = "(no changes)"
	}
	return rel, summary, diff, nil
}

func (s *Service) Write(p WriteParams) (string, error) {
	resolved, _, err := s.store.ResolvePath(p.Path)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(resolved); err != nil {
		return "", err
	}
	rel := s.store.RelOf(resolved)
	oldText, err := s.readExistingText(resolved)
	if err != nil {
		return "", err
	}
	newText, _, err := computeNewText(rel, oldText, p)
	if err != nil {
		return "", err
	}
	diff := UnifiedDiff("a/"+rel, "b/"+rel, oldText, newText)
	if diff == "" {
		diff = "(no changes)"
	}
	if p.DryRun {
		return fmt.Sprintf("Dry run for %s\n\n%s", rel, diff), nil
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return "", err
	}
	if err := writePreservingMode(resolved, []byte(newText)); err != nil {
		return "", err
	}
	s.cache.InvalidatePath(resolved)
	return fmt.Sprintf("Wrote %s (%d bytes)\n\n%s", rel, len(newText), diff), nil
}

func (s *Service) readExistingText(resolved string) (string, error) {
	st, err := os.Stat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory", s.store.RelOf(resolved))
	}
	snap, _, err := s.cache.GetFile(resolved, false, s.store.Get().MaxFileSizeBytes)
	if err != nil {
		return "", err
	}
	if snap.IsBinary {
		return "", fmt.Errorf("cannot write/edit binary file %s", s.store.RelOf(resolved))
	}
	return string(snap.Raw), nil
}

func computeNewText(rel, oldText string, p WriteParams) (string, string, error) {
	if p.Append && p.Content != nil {
		return oldText + *p.Content, fmt.Sprintf("Append %d bytes to %s", len(*p.Content), rel), nil
	}
	if p.Start > 0 {
		if p.Content == nil {
			return "", "", errors.New("content is required when patching by start/end lines")
		}
		updated, err := patchLineRange(oldText, p.Start, p.End, *p.Content)
		return updated, fmt.Sprintf("Patch lines %d..%d in %s", p.Start, p.End, rel), err
	}
	if p.Content != nil {
		return *p.Content, fmt.Sprintf("Write %s (%d bytes)", rel, len(*p.Content)), nil
	}
	edits := p.Edits
	if len(edits) == 0 && p.Old != "" && p.New != nil {
		edits = []TextEdit{{Old: p.Old, New: *p.New}}
	}
	if len(edits) == 0 {
		return "", "", errors.New("pass 'content' (full file) or 'old'+'new' / 'edits'")
	}
	updated, count, err := applyEdits(oldText, edits)
	return updated, fmt.Sprintf("Apply %d edit(s) to %s", count, rel), err
}

func applyEdits(text string, edits []TextEdit) (string, int, error) {
	cur := text
	total := 0
	for i, e := range edits {
		if e.Old == "" {
			return "", 0, fmt.Errorf("edit[%d]: old cannot be empty", i)
		}
		n := strings.Count(cur, e.Old)
		if n == 0 {
			return "", 0, fmt.Errorf("edit[%d]: old snippet not found", i)
		}
		if !e.ReplaceAll && n > 1 {
			return "", 0, fmt.Errorf("edit[%d]: old matched %d times (add context or set replace_all=true)", i, n)
		}
		if e.ReplaceAll {
			cur = strings.ReplaceAll(cur, e.Old, e.New)
			total += n
		} else {
			cur = strings.Replace(cur, e.Old, e.New, 1)
			total++
		}
	}
	return cur, total, nil
}

func patchLineRange(oldText string, start, end int, newContent string) (string, error) {
	lines := splitRawLines(oldText)
	if start-1 > len(lines) {
		return "", fmt.Errorf("start %d out of range (%d lines)", start, len(lines))
	}
	var rep []string
	if newContent != "" {
		rep = splitRawLines(newContent)
	}
	insertAt := start - 1
	resumeAt := end
	if end < start {
		resumeAt = insertAt
	} else if end > len(lines) {
		return "", fmt.Errorf("end %d out of range (%d lines)", end, len(lines))
	}
	out := make([]string, 0, insertAt+len(rep)+len(lines)-resumeAt)
	out = append(out, lines[:insertAt]...)
	out = append(out, rep...)
	out = append(out, lines[resumeAt:]...)
	res := strings.Join(out, "\n")
	if strings.HasSuffix(oldText, "\n") && res != "" {
		res += "\n"
	}
	return res, nil
}

func splitRawLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func (s *Service) ManageMutating(op string) bool {
	switch op {
	case "pwd", "":
		return false
	case "git":
		return false
	default:
		return true
	}
}

func (s *Service) PreviewManage(p ManageParams) (string, string, string, error) {
	switch p.Op {
	case "mkdir", "rm":
		res, _, err := s.store.ResolvePath(p.Path)
		if err != nil {
			return p.Path, "", "", err
		}
		rel := s.store.RelOf(res)
		return rel, fmt.Sprintf("%s %s", strings.ToUpper(p.Op), rel), fmt.Sprintf("OP: %s\nTARGET: %s\nRECURSIVE: %v", p.Op, res, p.Recursive), nil
	case "mv", "cp":
		r1, _, err := s.store.ResolvePath(p.Path)
		if err != nil {
			return p.Path, "", "", err
		}
		r2, _, err := s.store.ResolvePath(p.Dest)
		if err != nil {
			return p.Dest, "", "", err
		}
		return s.store.RelOf(r2), fmt.Sprintf("%s %s -> %s", strings.ToUpper(p.Op), s.store.RelOf(r1), s.store.RelOf(r2)), "", nil
	case "cd":
		return p.Path, "Switch workspace to " + p.Path, "", nil
	default:
		return p.Path, fmt.Sprintf("manage(%s)", p.Op), "", nil
	}
}

func (s *Service) Manage(ctx context.Context, p ManageParams) (string, error) {
	switch p.Op {
	case "pwd":
		return s.opPwd(), nil
	case "cd":
		return s.opCD(p.Path)
	case "git":
		return s.opGit(ctx, p.Args)
	case "mkdir":
		return s.opMkdir(p.Path)
	case "rm":
		return s.opRemove(p.Path, p.Recursive)
	case "mv":
		return s.opMove(p.Path, p.Dest)
	case "cp":
		return s.opCopy(p.Path, p.Dest, p.Overwrite)
	default:
		return "", fmt.Errorf("unknown op %q (use mkdir, mv, cp, rm, git, pwd, cd)", p.Op)
	}
}

func (s *Service) opPwd() string {
	st := s.store.Get()
	b, _ := json.Marshal(map[string]any{
		"project": st.ProjectRoot, "mode": st.Mode,
		"folder_jail": st.FolderJail, "rules": s.DetectInstructionFiles(),
	})
	return string(b)
}

func (s *Service) opCD(path string) (string, error) {
	if s.store.Get().FolderJail {
		return "", errors.New("cd disabled while folder jail is enabled; switch projects in the WebUI")
	}
	if err := s.store.SetProject(path); err != nil {
		return "", err
	}
	root := s.store.Get().ProjectRoot
	_ = s.cache.StartWatcher(root)
	s.cache.RefreshAll(root, true)
	return "Workspace: " + root, nil
}

func (s *Service) opGit(ctx context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return s.RunGit(ctx, "status", "--short", "--branch")
	}
	return s.RunGit(ctx, args...)
}

func (s *Service) opMkdir(path string) (string, error) {
	res, _, err := s.store.ResolvePath(path)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(res); err != nil {
		return "", err
	}
	if err := os.MkdirAll(res, 0o755); err != nil {
		return "", err
	}
	s.cache.InvalidatePath(res)
	return "Created " + s.store.RelOf(res), nil
}

func (s *Service) opRemove(path string, recursive bool) (string, error) {
	res, _, err := s.store.ResolvePath(path)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(res); err != nil {
		return "", err
	}
	if res == s.store.Get().ProjectRoot {
		return "", errors.New("refusing to delete active workspace root")
	}
	if recursive {
		err = os.RemoveAll(res)
	} else {
		err = os.Remove(res)
	}
	if err != nil {
		return "", err
	}
	s.cache.InvalidatePath(res)
	return "Deleted " + s.store.RelOf(res), nil
}

func (s *Service) opMove(src, dst string) (string, error) {
	r1, _, err := s.store.ResolvePath(src)
	if err != nil {
		return "", err
	}
	r2, _, err := s.store.ResolvePath(dst)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(r1); err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(r2); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(r2), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(r1, r2); err != nil {
		return "", err
	}
	s.cache.InvalidatePath(r1)
	s.cache.InvalidatePath(r2)
	return fmt.Sprintf("Moved %s -> %s", s.store.RelOf(r1), s.store.RelOf(r2)), nil
}

func (s *Service) opCopy(src, dst string, overwrite bool) (string, error) {
	r1, _, err := s.store.ResolvePath(src)
	if err != nil {
		return "", err
	}
	r2, _, err := s.store.ResolvePath(dst)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(r2); err != nil {
		return "", err
	}
	if err := copyRecursive(r1, r2, overwrite); err != nil {
		return "", err
	}
	s.cache.InvalidatePath(r2)
	return fmt.Sprintf("Copied %s -> %s", s.store.RelOf(r1), s.store.RelOf(r2)), nil
}

func writePreservingMode(resolved string, data []byte) error {
	perm := os.FileMode(0o644)
	if st, err := os.Stat(resolved); err == nil {
		perm = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(resolved), ".web2pc-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	_ = tmp.Chmod(perm)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, resolved)
}

func copyRecursive(src, dst string, overwrite bool) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return copyDir(src, dst, st.Mode().Perm(), overwrite)
	}
	return copyFile(src, dst, st.Mode().Perm(), overwrite)
}

func copyDir(src, dst string, perm os.FileMode, overwrite bool) error {
	if err := os.MkdirAll(dst, perm); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), overwrite); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, perm os.FileMode, overwrite bool) error {
	if !overwrite {
		if _, err := os.Stat(dst); err == nil {
			return fmt.Errorf("destination already exists: %s", dst)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
