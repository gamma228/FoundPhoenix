package certs

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const CAName = "FoundPhoenix Local Root CA"

type Manager struct {
	certPath   string
	keyPath    string
	bundlePath string

	caCert *x509.Certificate
	caKey  *rsa.PrivateKey

	mu    sync.RWMutex
	cache map[string]*tls.Certificate
}

func NewManager(dataDir string) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, err
	}
	m := &Manager{
		certPath:   filepath.Join(dataDir, "ca-cert.pem"),
		keyPath:    filepath.Join(dataDir, "ca-key.pem"),
		bundlePath: filepath.Join(dataDir, "ca-bundle.pem"),
		cache:      make(map[string]*tls.Certificate),
	}
	if err := m.loadOrCreateCA(); err != nil {
		return nil, err
	}
	if err := m.writeBundle(); err != nil {
		// Non-fatal; Windows store is primary
		_ = err
	}
	return m, nil
}

func (m *Manager) CertPath() string   { return m.certPath }
func (m *Manager) BundlePath() string { return m.bundlePath }

func (m *Manager) loadOrCreateCA() error {
	certPEM, err1 := os.ReadFile(m.certPath)
	keyPEM, err2 := os.ReadFile(m.keyPath)
	if err1 == nil && err2 == nil {
		cb, _ := pem.Decode(certPEM)
		kb, _ := pem.Decode(keyPEM)
		if cb != nil && kb != nil {
			cert, errC := x509.ParseCertificate(cb.Bytes)
			key, errK := x509.ParsePKCS1PrivateKey(kb.Bytes)
			if errC == nil && errK == nil && time.Now().Before(cert.NotAfter.Add(-24*time.Hour)) {
				m.caCert = cert
				m.caKey = key
				return nil
			}
		}
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	pubDER, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	ski := sha1.Sum(pubDER)

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   CAName,
			Organization: []string{"FoundPhoenix"},
		},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
		SubjectKeyId:          ski[:],
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("create CA cert: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}

	certBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	if err := os.WriteFile(m.certPath, certBytes, 0644); err != nil {
		return err
	}
	if err := os.WriteFile(m.keyPath, keyBytes, 0600); err != nil {
		return err
	}

	m.caCert = cert
	m.caKey = key
	return nil
}

// writeBundle exports the FoundPhoenix CA cert alongside Windows Root CAs into ca-bundle.pem
// so tools honoring SSL_CERT_FILE also trust both real servers and our local MITM certs.
func (m *Manager) writeBundle() error {
	caPEM, err := os.ReadFile(m.certPath)
	if err != nil {
		return err
	}
	// Try to export Windows trusted root certs via PowerShell so SSL_CERT_FILE doesn't drop system roots
	psCmd := `$certs = Get-ChildItem Cert:\LocalMachine\Root, Cert:\CurrentUser\Root -ErrorAction SilentlyContinue | Sort-Object Thumbprint -Unique; foreach ($c in $certs) { "-----BEGIN CERTIFICATE-----"; [Convert]::ToBase64String($c.RawData, 'InsertLineBreaks'); "-----END CERTIFICATE-----" }`
	out, err := exec.Command("powershell", "-NoProfile", "-Command", psCmd).Output()
	if err != nil || len(out) < 1000 {
		return os.WriteFile(m.bundlePath, caPEM, 0644)
	}
	combined := append(out, '\n')
	combined = append(combined, caPEM...)
	return os.WriteFile(m.bundlePath, combined, 0644)
}

func (m *Manager) Thumbprint() string {
	sum := sha1.Sum(m.caCert.Raw)
	return fmt.Sprintf("%X", sum)
}

// IsInstalledInWindowsStore checks if our CA thumbprint is already in CurrentUser\Root.
func (m *Manager) IsInstalledInWindowsStore() bool {
	tp := m.Thumbprint()
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		fmt.Sprintf(`(Test-Path "Cert:\CurrentUser\Root\%s")`, tp)).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(strings.ToLower(string(out))) == "true"
}

// InstallInWindowsStore installs the CA certificate into the current user's Trusted Root store.
// Windows will display a standard confirmation dialog once for the user.
func (m *Manager) InstallInWindowsStore() error {
	if m.IsInstalledInWindowsStore() {
		return nil
	}
	cmd := exec.Command("certutil", "-user", "-addstore", "Root", m.certPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("certutil addstore failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UninstallFromWindowsStore removes the FoundPhoenix CA certificate from CurrentUser\Root.
func (m *Manager) UninstallFromWindowsStore() error {
	cmd := exec.Command("certutil", "-user", "-delstore", "Root", m.Thumbprint())
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("certutil delstore failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// GetCertificate returns a signed leaf TLS certificate for the requested hostname.
func (m *Manager) GetCertificate(host string) (*tls.Certificate, error) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSpace(host))

	m.mu.RLock()
	if cert, ok := m.cache[host]; ok {
		m.mu.RUnlock()
		return cert, nil
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if cert, ok := m.cache[host]; ok {
		return cert, nil
	}

	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   host,
			Organization: []string{"FoundPhoenix Local Proxy"},
		},
		NotBefore:      time.Now().Add(-1 * time.Hour),
		NotAfter:       time.Now().AddDate(1, 0, 0),
		KeyUsage:       x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:    []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		AuthorityKeyId: m.caCert.SubjectKeyId,
	}

	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
		if strings.HasSuffix(host, ".discord.com") {
			tmpl.DNSNames = append(tmpl.DNSNames, "*.discord.com", "discord.com")
		} else if strings.HasSuffix(host, ".discord.gg") {
			tmpl.DNSNames = append(tmpl.DNSNames, "*.discord.gg", "gateway.discord.gg")
		}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, m.caCert, &leafKey.PublicKey, m.caKey)
	if err != nil {
		return nil, err
	}

	tlsCert := &tls.Certificate{
		Certificate: [][]byte{der, m.caCert.Raw},
		PrivateKey:  leafKey,
	}
	m.cache[host] = tlsCert
	return tlsCert, nil
}
