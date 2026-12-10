package hostrollout

// ChannelPubKeyPEM is the public half of the rollout channel key, which a
// Mac's repose-hostd-update carries compiled in; a Linux host reads the
// same text from /etc/repose/channel.pub
// (images/hostd-bundle/host/etc/repose/channel.pub). `repose-admin rollout
// init` makes the key and prints this half (DECISIONS I-2064). Empty, the
// updaters take the newest hostd release, as before I-2064.
// TestChannelKeyMatchesTheLinuxFile holds the two copies together.
const ChannelPubKeyPEM = ``
