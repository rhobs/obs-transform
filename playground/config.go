// Package playground configures the local browser playground.
package playground

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"text/template"
	"time"
)

//go:embed testdata/*
var fixtures embed.FS

type Tenant struct {
	Name, Username, Hostname, Authority, URL string
}

type Config struct {
	AuthHostname, AuthAuthority, AuthURL string
	Tenants                              []Tenant
}

func NewConfig(port int) (Config, error) {
	if port < 1024 || port > 65535 {
		return Config{}, fmt.Errorf("playground port must be between 1024 and 65535")
	}
	hostname := "auth.127.0.0.1.nip.io"
	authority := hostname + ":" + strconv.Itoa(port)
	config := Config{AuthHostname: hostname, AuthAuthority: authority, AuthURL: "https://" + authority + "/oidc"}
	for _, value := range []struct{ name, username string }{{"prod-west", "alice"}, {"staging", "bob"}} {
		hostname := value.name + ".127.0.0.1.nip.io"
		authority := hostname + ":" + strconv.Itoa(port)
		config.Tenants = append(config.Tenants, Tenant{value.name, value.username, hostname, authority, "https://" + authority})
	}
	return config, nil
}

func (c Config) Hosts() []Tenant {
	return append([]Tenant{{Name: "oauth2", Hostname: c.AuthHostname, Authority: c.AuthAuthority, URL: "https://" + c.AuthAuthority}}, c.Tenants...)
}

// Prepare preserves TLS and rotates the cookie key for each mock issuer restart.
func Prepare(directory string, config Config) error {
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	complete := exists(filepath.Join(directory, "tls.crt"))
	for _, host := range config.Hosts() {
		complete = complete && exists(filepath.Join(directory, host.Name+".crt")) && exists(filepath.Join(directory, host.Name+".key"))
	}
	if !complete {
		if err := certificates(directory, config); err != nil {
			return err
		}
		// Regenerate the mock server's keystore with the new certificate.
		if err := os.Remove(filepath.Join(directory, "tls.p12")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if !exists(filepath.Join(directory, "tls.p12")) {
		command := exec.Command("openssl", "pkcs12", "-export", "-in", filepath.Join(directory, "oauth2.crt"),
			"-inkey", filepath.Join(directory, "oauth2.key"), "-certfile", filepath.Join(directory, "tls.crt"), "-out", filepath.Join(directory, "tls.p12"),
			"-name", "playground", "-passout", "pass:playground")
		if err := command.Run(); err != nil {
			return fmt.Errorf("create local TLS keystore (requires OpenSSL): %w", err)
		}
		if err := os.Chmod(filepath.Join(directory, "tls.p12"), 0600); err != nil {
			return err
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	data := struct {
		Config
		HMAC string
	}{config, base64.StdEncoding.EncodeToString(key)}
	for _, name := range []string{"envoy.yaml", "oauth2.json"} {
		parsed, err := template.ParseFS(fixtures, "testdata/"+name+".tmpl")
		if err != nil {
			return err
		}
		file, err := os.OpenFile(filepath.Join(directory, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := file.Chmod(0600); err != nil {
			_ = file.Close()
			return err
		}
		err = parsed.Execute(file, data)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	for _, host := range config.Hosts() {
		contents := fmt.Sprintf(`version_info: "1"
resources:
  - "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret
    name: server-%s
    tls_certificate:
      certificate_chain: {filename: /etc/playground/%s.crt}
      private_key: {filename: /etc/playground/%s.key}
`, host.Name, host.Name, host.Name)
		if err := os.WriteFile(filepath.Join(directory, "server-"+host.Name+".yaml"), []byte(contents), 0644); err != nil {
			return err
		}
	}
	return nil
}

func exists(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Size() > 0
}

func certificates(directory string, config Config) error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	cert := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "obs-ext-proc playground"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "tls.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return err
	}
	for _, host := range config.Hosts() {
		leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return err
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			return err
		}
		names := []string{host.Hostname}
		if host.Name == "oauth2" {
			names = append(names, "oauth2")
		}
		leaf := &x509.Certificate{
			SerialNumber: serial, Subject: pkix.Name{CommonName: host.Hostname}, DNSNames: names,
			NotBefore: cert.NotBefore, NotAfter: cert.NotAfter,
			KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, cert, &leafKey.PublicKey, key)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, host.Name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, host.Name+".key"), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(leafKey)}), 0600); err != nil {
			return err
		}
	}
	return nil
}
