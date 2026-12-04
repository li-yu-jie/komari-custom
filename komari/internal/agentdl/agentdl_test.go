package agentdl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupTemplates(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(tplDir, 0755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tplDir, "install.sh"),
		[]byte("os_name=\"linux\"\narch=\"amd64\"\ndl_ok=\"\"\n"), 0644)
	os.WriteFile(filepath.Join(tplDir, "install.ps1"), []byte(strings.Join([]string{
		`$InstallVersion = ""`,
		`Log-Info "URL: $DownloadUrl"`,
		"Invoke-WebRequest -Uri $DownloadUrl -OutFile $AgentPath -UseBasicParsing",
		"Invoke-WebRequest -Uri $NssmZipUrl -OutFile $TempNssmZipPath -UseBasicParsing",
		`$NssmVersion = "2.24"`,
		`$NssmZipUrl = "https://nssm.cc/release/nssm-$NssmVersion.zip"`,
	}, "\n")), 0644)
}

func TestRenderSh(t *testing.T) {
	setupTemplates(t)
	s, err := renderSh("http://1.2.3.4:8080")
	if err != nil {
		t.Fatal(err)
	}
	want := `download_urls="http://1.2.3.4:8080/agent?os=${os_name}&arch=${arch}&version=1.6.20"`
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in output:\n%s", want, s)
	}
}

func TestRenderPs1(t *testing.T) {
	setupTemplates(t)
	s, err := renderPs1("http://1.2.3.4:8080")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`$InstallVersion = "1.6.20"`,
		`$DownloadUrl = "http://1.2.3.4:8080/agent?os=windows&arch=$arch&version=1.6.20"`,
		"-TimeoutSec 900",
		"[TrustAll]::Enable()",
		"http://1.2.3.4:8080/nssm-2.24.zip",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in output:\n%s", want, s)
		}
	}
}
