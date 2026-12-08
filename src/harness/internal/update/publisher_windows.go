//go:build windows

package update

import (
	"crypto/x509"
	"errors"
	"fmt"
	//lint:ignore typeassert WinTrustData and CryptQueryObject take the file name and trust data as unsafe.Pointer sized by unsafe.Sizeof, CryptMsgGetParam is called through LazyProc.Call, and the signer certificate is read with unsafe.Slice
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	crypt32          = windows.NewLazySystemDLL("crypt32.dll")
	cryptMsgGetParam = crypt32.NewProc("CryptMsgGetParam")
	cryptMsgClose    = crypt32.NewProc("CryptMsgClose")
)

// cmsgSignerCertInfoParam is CMSG_SIGNER_CERT_INFO_PARAM (wincrypt.h): the
// signer's issuer and serial number, as a CERT_INFO.
const cmsgSignerCertInfoParam = 7

// signer is the verified Authenticode signer of path: "" when the file carries
// no signature, the signer certificate's subject when WinVerifyTrust accepts
// it, and an error for any other outcome (a bad digest, an untrusted chain, a
// file that is not a signable program), so a check that cannot run refuses.
func signer(path string) (string, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	data := &windows.WinTrustData{
		Size:             uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:         windows.WTD_UI_NONE,
		RevocationChecks: windows.WTD_REVOKE_NONE,
		UnionChoice:      windows.WTD_CHOICE_FILE,
		StateAction:      windows.WTD_STATEACTION_VERIFY,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&windows.WinTrustFileInfo{
			Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
			FilePath: p16,
		}),
	}
	verr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	if errors.Is(verr, windows.Errno(windows.TRUST_E_NOSIGNATURE)) {
		return "", nil
	}
	if verr != nil {
		return "", fmt.Errorf("the Authenticode signature does not verify: %w", verr)
	}
	return signerSubject(p16)
}

// signerSubject reads the subject of the certificate that signed the embedded
// signature of a file WinVerifyTrust accepted.
func signerSubject(p16 *uint16) (string, error) {
	var store, msg windows.Handle
	if err := windows.CryptQueryObject(windows.CERT_QUERY_OBJECT_FILE, unsafe.Pointer(p16),
		windows.CERT_QUERY_CONTENT_FLAG_PKCS7_SIGNED_EMBED, windows.CERT_QUERY_FORMAT_FLAG_BINARY, 0,
		nil, nil, nil, &store, &msg, nil); err != nil {
		return "", fmt.Errorf("cannot read the embedded signature: %w", err)
	}
	defer windows.CertCloseStore(store, 0)
	defer cryptMsgClose.Call(uintptr(msg))
	var size uint32
	if r, _, err := cryptMsgGetParam.Call(uintptr(msg), cmsgSignerCertInfoParam, 0, 0, uintptr(unsafe.Pointer(&size))); r == 0 {
		return "", fmt.Errorf("cannot read the signer: %w", err)
	}
	info := make([]byte, size)
	if r, _, err := cryptMsgGetParam.Call(uintptr(msg), cmsgSignerCertInfoParam, 0, uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&size))); r == 0 {
		return "", fmt.Errorf("cannot read the signer: %w", err)
	}
	cert, err := windows.CertFindCertificateInStore(store, windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING, 0,
		windows.CERT_FIND_SUBJECT_CERT, unsafe.Pointer(&info[0]), nil)
	if err != nil {
		return "", fmt.Errorf("cannot find the signer's certificate: %w", err)
	}
	defer windows.CertFreeCertificateContext(cert)
	parsed, err := x509.ParseCertificate(unsafe.Slice(cert.EncodedCert, cert.Length))
	if err != nil {
		return "", fmt.Errorf("cannot parse the signer's certificate: %w", err)
	}
	if parsed.Subject.String() == "" {
		return "", errors.New("the signer's certificate names no subject")
	}
	return parsed.Subject.String(), nil
}
