package agent

import (
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// The tests in agent_test drive a native reply through these, since only they can build the
// real edges: socketedge and loopback import this package.
var (
	StartLateNativeReply      = startLateNativeReply
	PublishTheLateChunkAndCut = publishTheLateChunkAndCut
	StartNativeReply          = startNativeReply
)

// PublishReplyAudio publishes d of silence as the reply's next audio.
func PublishReplyAudio(a *Agent, d time.Duration) { a.replyAudio(replySilence(d)) }

// SettleCutReply settles the reply as cut by the caller, with audioMs of audio in all.
func SettleCutReply(a *Agent, audioMs float64) {
	a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: audioMs})
}

const ThirdOfTheLateReply = thirdOfTheLateReply
