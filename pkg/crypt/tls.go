package crypt

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	tlsObsMu sync.RWMutex
	tlsObs   = make(map[string]TLSObservation)
)

// IsPostQuantumCurve reports whether a TLS 1.3 key-exchange CurveID uses a hybrid ML-KEM group.
func IsPostQuantumCurve(id tls.CurveID) bool {
	switch id {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	default:
		return false
	}
}

// CurveName formats a tls.CurveID into a human-readable label.
func CurveName(id tls.CurveID) string {
	switch id {
	case tls.X25519MLKEM768:
		return "X25519MLKEM768"
	case tls.SecP256r1MLKEM768:
		return "SecP256r1MLKEM768"
	case tls.SecP384r1MLKEM1024:
		return "SecP384r1MLKEM1024"
	case tls.X25519:
		return "X25519"
	case tls.CurveP256:
		return "P-256"
	case tls.CurveP384:
		return "P-384"
	case tls.CurveP521:
		return "P-521"
	case 0:
		return "none"
	default:
		return fmt.Sprintf("CurveID(%d)", uint16(id))
	}
}

func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLS 1.3"
	case tls.VersionTLS12:
		return "TLS 1.2"
	default:
		return fmt.Sprintf("0x%04x", v)
	}
}

func peerCertAlgoName(cs tls.ConnectionState) string {
	if len(cs.PeerCertificates) == 0 {
		return "none"
	}
	switch cs.PeerCertificates[0].PublicKey.(type) {
	case *ecdsa.PublicKey:
		return "ECDSA (classical)"
	case *rsa.PublicKey:
		return "RSA (classical)"
	case ed25519.PublicKey:
		return "Ed25519 (classical)"
	default:
		return cs.PeerCertificates[0].PublicKeyAlgorithm.String()
	}
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func recordTLSObservation(cs tls.ConnectionState) {
	host := cs.ServerName
	if host == "" {
		host = "unknown"
	}
	obs := TLSObservation{
		Host:          host,
		Version:       tlsVersionName(cs.Version),
		Curve:         CurveName(cs.CurveID),
		CurveID:       uint16(cs.CurveID),
		IsPostQuantum: IsPostQuantumCurve(cs.CurveID),
		CipherSuite:   tls.CipherSuiteName(cs.CipherSuite),
		PeerCertAlgo:  peerCertAlgoName(cs),
		ObservedAt:    time.Now().UTC(),
	}
	tlsObsMu.Lock()
	if _, exists := tlsObs[host]; !exists && len(tlsObs) >= 256 {
		clear(tlsObs)
	}
	tlsObs[host] = obs
	tlsObsMu.Unlock()
}

// LastTLSObservations returns the latest recorded TLS handshake parameters sorted by host.
func LastTLSObservations() []TLSObservation {
	tlsObsMu.RLock()
	out := make([]TLSObservation, 0, len(tlsObs))
	for _, obs := range tlsObs {
		out = append(out, obs)
	}
	tlsObsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// ClearTLSObservations resets recorded TLS observations.
func ClearTLSObservations() {
	tlsObsMu.Lock()
	clear(tlsObs)
	tlsObsMu.Unlock()
}

// ConfigureTLS applies PQC TLS 1.3 key-exchange preferences and real handshake
// verification onto tlsCfg. When strict is true, connections to non-loopback
// hosts that fall back to classical key exchange are rejected.
func ConfigureTLS(tlsCfg *tls.Config, suite Suite, strict bool) {
	if tlsCfg == nil {
		return
	}
	parsed, err := ParseSuite(string(suite))
	if err != nil {
		parsed = SuiteStandard
	}
	tlsCfg.MinVersion = tls.VersionTLS13

	var curves []tls.CurveID
	if parsed == SuiteHigh {
		curves = []tls.CurveID{
			tls.SecP384r1MLKEM1024,
			tls.X25519MLKEM768,
			tls.SecP256r1MLKEM768,
		}
	} else {
		curves = []tls.CurveID{
			tls.X25519MLKEM768,
			tls.SecP384r1MLKEM1024,
			tls.SecP256r1MLKEM768,
		}
	}
	if !strict {
		curves = append(curves, tls.X25519, tls.CurveP384, tls.CurveP256)
	}
	tlsCfg.CurvePreferences = curves

	prevVerify := tlsCfg.VerifyConnection
	tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
		recordTLSObservation(cs)
		if prevVerify != nil {
			if err := prevVerify(cs); err != nil {
				return err
			}
		}
		if strict && !IsPostQuantumCurve(cs.CurveID) && !isLoopbackHost(cs.ServerName) {
			return fmt.Errorf("strict PQC TLS rejected classical key exchange %s from %q", CurveName(cs.CurveID), cs.ServerName)
		}
		return nil
	}
}
