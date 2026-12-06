package server

import (
	"errors"
	"time"
)

var errFake = errors.New("fake failure")

func timeNow() time.Time { return time.Now() }
