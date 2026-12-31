package host

import (
	"strings"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// PlayoutDelayURI is the WebRTC playout-delay RTP header extension URI.
// Setting min=0, max=0 instructs Chrome/Edge/Android WebRTC decoders to render
// frames immediately without extra jitter-buffer holdback.
const PlayoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// PlayoutDelayInterceptorFactory creates a PlayoutDelayInterceptor.
type PlayoutDelayInterceptorFactory struct{}

func (f *PlayoutDelayInterceptorFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	return &playoutDelayInterceptor{}, nil
}

type playoutDelayInterceptor struct {
	interceptor.NoOp
}

func (p *playoutDelayInterceptor) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var extID uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == PlayoutDelayURI {
			extID = uint8(ext.ID)
			break
		}
	}
	if extID == 0 || !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return writer
	}

	// 3 zero bytes encode min_delay=0, max_delay=0 (units of 10ms).
	zeroDelay := []byte{0x00, 0x00, 0x00}
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		_ = header.SetExtension(extID, zeroDelay)
		return writer.Write(header, payload, attrs)
	})
}
