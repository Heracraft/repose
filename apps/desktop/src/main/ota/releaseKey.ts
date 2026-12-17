// Pinned ECDSA P-256 release signing public key.
// Must remain byte-for-byte identical to:
//   - install.sh (RELEASE_PUBKEY)
//   - internal/cli/versionupdate.go (releasePubKeyPEM)
//   - internal/machost/manifest.go (ReleasePubKeyPEM)
export const RELEASE_PUBKEY_PEM = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEzGfgguQH61tcd28NNaDeMgVcTFlo
XArVCtk/sWAEANMmWuj7RwF/vxjjSVfXZrGwRG0PQdmP84OFft2mFHOK0A==
-----END PUBLIC KEY-----`;
