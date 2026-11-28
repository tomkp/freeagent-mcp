package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tomkp/freeagent-mcp/internal/config"
)

// The access switches are enforced in request bodies too, because FreeAgent has side
// doors: invoice flags make FreeAgent email customers on its own, and nested item lists
// delete entries marked with _destroy.

// ---------------------------------------------------------------- email

// sendFlagOn returns the name of a field (at any depth) that looks like an instruction to
// send something, such as send_new_invoice_emails, send_reminder_emails or
// send_thank_you_emails, set to anything other than false; or "" if there is none.
func sendFlagOn(v any) string {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if n := normKey(k); strings.HasPrefix(n, "send") || n == "usetemplate" {
				if b, ok := val.(bool); !ok || b {
					if s, isStr := val.(string); !isStr || !strings.EqualFold(s, "false") {
						return k
					}
				}
			}
			if k := sendFlagOn(val); k != "" {
				return k
			}
		}
	case []any:
		for _, val := range x {
			if k := sendFlagOn(val); k != "" {
				return k
			}
		}
	case []Obj:
		for _, val := range x {
			if k := sendFlagOn(val); k != "" {
				return k
			}
		}
	}
	return ""
}

func normKey(k string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(k))
}

// checkRawEmail refuses fields that could make FreeAgent send an email.
func checkRawEmail(v any, where string) error {
	if k := sendFlagOn(v); k != "" {
		return fmt.Errorf("the %s sets %q, which might send an email; emailing is disabled. Set FREEAGENT_ALLOW_EMAIL=true to allow it", where, k)
	}
	return nil
}

// ---------------------------------------------------------------- payments

// directDebitOn returns the name of a field that would have FreeAgent take a payment from
// the customer (GoCardless), or "". freeagent-mcp never turns these on.
func directDebitOn(v any) string {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if strings.Contains(normKey(k), "gocardless") {
				if b, ok := val.(bool); !ok || b {
					return k
				}
			}
			if k := directDebitOn(val); k != "" {
				return k
			}
		}
	case []any:
		for _, val := range x {
			if k := directDebitOn(val); k != "" {
				return k
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------- deletes

// destroyOn returns the path of a nested entry marked for deletion with _destroy, or "".
func destroyOn(v any, at string) string {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if normKey(k) == "destroy" && val != nil && val != false && val != "0" && val != "false" {
				return at
			}
			if p := destroyOn(val, joinKey(at, k)); p != "" {
				return p
			}
		}
	case []any:
		for i, val := range x {
			if p := destroyOn(val, fmt.Sprintf("%s[%d]", at, i)); p != "" {
				return p
			}
		}
	case []Obj:
		for i, val := range x {
			if p := destroyOn(val, fmt.Sprintf("%s[%d]", at, i)); p != "" {
				return p
			}
		}
	}
	return ""
}

func joinKey(at, k string) string {
	if at == "" {
		return k
	}
	return at + "." + k
}

// checkFields applies the switches to raw fields a model passes in `extra` or `changes`:
// with email off they must not turn on a flag that has FreeAgent email the customer, with
// deletes off they must not mark nested entries for deletion, and they must never turn on
// Direct Debit collection.
func (c *Context) checkFields(raw any) error {
	if raw == nil {
		return nil
	}
	if !c.AllowEmail {
		if err := checkRawEmail(raw, "raw fields (extra or changes)"); err != nil {
			return err
		}
	}
	if !c.AllowDeletes {
		if p := destroyOn(raw, ""); p != "" {
			return fmt.Errorf("the raw fields mark %s for deletion (_destroy), and delete access is disabled (FREEAGENT_ALLOW_DELETES=false)", or(p, "an entry"))
		}
	}
	if k := directDebitOn(raw); k != "" {
		return fmt.Errorf("the raw fields set %q, which would have FreeAgent collect payment from the customer by Direct Debit; freeagent-mcp doesn't do that, so set it up in FreeAgent itself", k)
	}
	return nil
}

// ---------------------------------------------------------------- local files

// filesPath checks that p (absolute, or relative to FREEAGENT_FILES_DIR) is inside
// FREEAGENT_FILES_DIR once symlinks are resolved, and isn't the token file or a
// secret. It returns the path relative to FREEAGENT_FILES_DIR.
func (c *Context) filesPath(p string) (string, error) {
	if c.FilesDir == "" {
		return "", errors.New("reading and saving local files is disabled. Send attachments as content_base64, or set FREEAGENT_FILES_DIR to a directory this server may use for file_path and save_to")
	}
	if p == "" {
		return "", errors.New("empty path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.FilesDir, p)
	}
	real := resolveExisting(filepath.Clean(p))
	if !config.Within(real, c.FilesDir) {
		return "", fmt.Errorf("%s is outside FREEAGENT_FILES_DIR (%s)", p, c.FilesDir)
	}
	if config.Within(real, config.SecretsDir) || c.isTokenPath(real) {
		return "", fmt.Errorf("refusing to use %s: it holds credentials", p)
	}
	return filepath.Rel(c.FilesDir, real)
}

// resolveExisting resolves symlinks in the longest existing prefix of p.
func resolveExisting(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(resolveExisting(parent), filepath.Base(p))
}

// isTokenPath reports whether p is a file that holds credentials (the token file or the
// saved app) or one of its lock and temporary files.
func (c *Context) isTokenPath(p string) bool {
	if c.Client == nil || c.Client.Auth == nil {
		return false
	}
	for _, file := range c.Client.Auth.CredentialFiles() {
		abs, err := filepath.Abs(file)
		if err != nil {
			continue
		}
		abs = resolveExisting(abs)
		if p == abs || strings.HasPrefix(p, abs+".") {
			return true
		}
	}
	return false
}

// isTokenFile reports whether an open file is one that holds credentials, however it was reached.
func (c *Context) isTokenFile(st os.FileInfo) bool {
	if c.Client == nil || c.Client.Auth == nil {
		return false
	}
	for _, file := range c.Client.Auth.CredentialFiles() {
		if cst, err := os.Stat(file); err == nil && os.SameFile(st, cst) {
			return true
		}
	}
	return false
}

// maxLocalFileBytes caps files read from FREEAGENT_FILES_DIR (bank statements can be
// larger than attachments).
const maxLocalFileBytes = 10 << 20

// readLocalFile reads a file_path from FREEAGENT_FILES_DIR.
func (c *Context) readLocalFile(p string) ([]byte, error) {
	rel, err := c.filesPath(p)
	if err != nil {
		return nil, err
	}
	// os.Root refuses anything that escapes the directory, even if a symlink changes after the check above.
	root, err := os.OpenRoot(c.FilesDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	if c.isTokenFile(st) {
		return nil, fmt.Errorf("refusing to use %s: it holds credentials", p)
	}
	if st.Size() > maxLocalFileBytes {
		return nil, fmt.Errorf("%s is larger than 10 MB", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxLocalFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxLocalFileBytes {
		return nil, fmt.Errorf("%s is larger than 10 MB", p)
	}
	return data, nil
}

// saveLocalFile writes a downloaded file to saveTo (a directory or a file path inside
// FREEAGENT_FILES_DIR) without overwriting anything, and returns where it went.
func (c *Context) saveLocalFile(saveTo, name string, data []byte) (string, error) {
	rel, err := c.filesPath(saveTo)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(c.FilesDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if st, err := root.Stat(rel); err == nil && st.IsDir() {
		base := filepath.Base(name)
		if base == "." || base == ".." || base == string(filepath.Separator) {
			base = "download"
		}
		if rel, err = c.filesPath(filepath.Join(c.FilesDir, rel, base)); err != nil {
			return "", err
		}
	}
	target := filepath.Join(c.FilesDir, rel)
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%s already exists; choose another save_to", target)
		}
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return target, f.Close()
}
