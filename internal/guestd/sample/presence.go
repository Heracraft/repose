package sample

import "time"

// AppInputHold is how long a Desktop prompt stands for the last input on
// a machine whose tmux cannot be read (a herdr machine): the api's own
// InputIdle (I-1272). After it, the guest sends 0, "no answer", and the
// api falls back to the session counts as it always has there (I-1774).
const AppInputHold = 5 * time.Minute
