package gcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/provider"
)

// detectEnv is what Detect reads from the computer. Tests replace it.
type detectEnv struct {
	getenv   func(string) string
	home     func() (string, error)
	readFile func(string) ([]byte, error)
	// gcloudProject runs `gcloud config get-value project` and returns its
	// output, or "" when gcloud is missing or has no project.
	gcloudProject func(ctx context.Context) string
}

func systemEnv() detectEnv {
	return detectEnv{
		getenv:   os.Getenv,
		home:     os.UserHomeDir,
		readFile: os.ReadFile,
		gcloudProject: func(ctx context.Context) string {
			path, err := exec.LookPath("gcloud")
			if err != nil {
				return ""
			}
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(cctx, path, "config", "get-value", "project", "--quiet").Output()
			if err != nil {
				return ""
			}
			return string(out)
		},
	}
}

// Detect looks for a Google Cloud login on this computer:
//
//   - the file that GOOGLE_APPLICATION_CREDENTIALS names, or
//   - the Application Default Credentials file of gcloud
//     (~/.config/gcloud/application_default_credentials.json), which
//     `gcloud auth application-default login` writes.
//
// A service account key holds its project. For a login of a person, the
// project is the one of `gcloud config get-value project`, and else the
// quota project of the credentials file.
func Detect(ctx context.Context) (provider.Credentials, string, bool) {
	return detect(ctx, systemEnv())
}

func detect(ctx context.Context, env detectEnv) (provider.Credentials, string, bool) {
	type adcFile struct {
		Type         string `json:"type"`
		ProjectID    string `json:"project_id"`
		QuotaProject string `json:"quota_project_id"`
		Email        string `json:"client_email"`
	}
	read := func(path string) (adcFile, []byte, bool) {
		var f adcFile
		if path == "" {
			return f, nil, false
		}
		raw, err := env.readFile(path)
		if err != nil || json.Unmarshal(raw, &f) != nil || f.Type == "" {
			return f, nil, false
		}
		return f, raw, true
	}

	gcloudDir := env.getenv("CLOUDSDK_CONFIG")
	if gcloudDir == "" {
		if home, err := env.home(); err == nil && home != "" {
			gcloudDir = filepath.Join(home, ".config", "gcloud")
		}
	}

	file, raw, ok := read(env.getenv("GOOGLE_APPLICATION_CREDENTIALS"))
	from := "GOOGLE_APPLICATION_CREDENTIALS"
	if !ok && gcloudDir != "" {
		file, raw, ok = read(filepath.Join(gcloudDir, "application_default_credentials.json"))
		from = "gcloud"
	}
	if !ok {
		return nil, "", false
	}

	if file.Type == "service_account" {
		if file.ProjectID == "" {
			return nil, "", false
		}
		// The key goes into the credentials, so that the provider works
		// when the variable is not set, for example in the macOS app.
		creds := provider.Credentials{FieldProject: file.ProjectID, FieldKey: string(raw)}
		return creds, "the service account key in " + from + " (project " + file.ProjectID + ")", true
	}

	// A login of a person, or another kind of credentials file. The file
	// holds no project of its own, and the provider reads the file again
	// through Application Default Credentials.
	// gcloud needs a second to start, so ask it only when its files say
	// nothing.
	project := firstProject(env.getenv("CLOUDSDK_CORE_PROJECT"), activeConfigProject(env, gcloudDir))
	if project == "" {
		project = firstProject(env.gcloudProject(ctx))
	}
	project = firstProject(
		project,
		file.QuotaProject,
		env.getenv("GOOGLE_CLOUD_PROJECT"),
	)
	if project == "" {
		return nil, "", false
	}
	source := "the gcloud login (project " + project + ")"
	if from != "gcloud" {
		source = "the login in GOOGLE_APPLICATION_CREDENTIALS (project " + project + ")"
	}
	return provider.Credentials{FieldProject: project}, source, true
}

// firstProject returns the first value that looks like a project ID.
func firstProject(values ...string) string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || v == "(unset)" || strings.ContainsAny(v, " \t\n/") {
			continue
		}
		return v
	}
	return ""
}

// activeConfigProject reads the project from the active configuration of
// gcloud. It is the answer of `gcloud config get-value project` without a
// run of gcloud, which an app started from the Finder may not find.
func activeConfigProject(env detectEnv, gcloudDir string) string {
	if gcloudDir == "" {
		return ""
	}
	name := "default"
	if n := env.getenv("CLOUDSDK_ACTIVE_CONFIG_NAME"); n != "" && !strings.ContainsAny(n, "/\\") {
		name = n
	} else if raw, err := env.readFile(filepath.Join(gcloudDir, "active_config")); err == nil {
		if n := strings.TrimSpace(string(raw)); n != "" && !strings.ContainsAny(n, "/\\") {
			name = n
		}
	}
	raw, err := env.readFile(filepath.Join(gcloudDir, "configurations", "config_"+name))
	if err != nil {
		return ""
	}
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "core" {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "project" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
