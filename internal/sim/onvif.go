package sim

import (
	"context"
	"crypto/sha1" //nolint:gosec // the WS-Security profile prescribes it
	"crypto/subtle"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const (
	// The cameras' clocks are wrong, as they often are.
	clockError = -47 * time.Minute
	// How old the proof of a password may be, by the camera's own clock.
	proofAge = 10 * time.Second

	soapStart = `<?xml version="1.0" encoding="UTF-8"?><env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:tds="http://www.onvif.org/ver10/device/wsdl" xmlns:trt="http://www.onvif.org/ver10/media/wsdl" ` +
		`xmlns:tt="http://www.onvif.org/ver10/schema" xmlns:ter="http://www.onvif.org/ver10/error">`
	soapFault = `<env:Fault><env:Code><env:Value>env:Sender</env:Value><env:Subcode><env:Value>%s</env:Value></env:Subcode></env:Code>` +
		`<env:Reason><env:Text xml:lang="en">%s</env:Text></env:Reason></env:Fault>`

	discovery = `xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" ` +
		`xmlns:dn="http://www.onvif.org/ver10/network/wsdl"`
	probeMatch = `<?xml version="1.0" encoding="UTF-8"?><env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" ` + discovery + `>` +
		`<env:Header><wsa:MessageID>uuid:%s</wsa:MessageID><wsa:RelatesTo>%s</wsa:RelatesTo>` +
		`<wsa:To>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</wsa:To>` +
		`<wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ProbeMatches</wsa:Action></env:Header>` +
		`<env:Body><d:ProbeMatches><d:ProbeMatch><wsa:EndpointReference><wsa:Address>urn:uuid:%s</wsa:Address></wsa:EndpointReference>` +
		`<d:Types>dn:NetworkVideoTransmitter</d:Types><d:Scopes>onvif://www.onvif.org/type/video_encoder ` +
		`onvif://www.onvif.org/hardware/camsim onvif://www.onvif.org/name/%s</d:Scopes><d:XAddrs>%s</d:XAddrs>` +
		`<d:MetadataVersion>1</d:MetadataVersion></d:ProbeMatch></d:ProbeMatches></env:Body></env:Envelope>`
)

// VideoCameras are the cameras of the site that have video. They draw it themselves; another server makes H.264 out of
// the pictures and offers it over RTSP.
type VideoCameras struct {
	User, Password string
	// The host and the port of that server.
	RTSPHost string
	Scenes   map[string]*Scene
	Names    map[string]string
}

// Handler serves the pictures and the ONVIF services of every camera.
func (v *VideoCameras) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pictures/{stream}", func(w http.ResponseWriter, r *http.Request) {
		scene, ok := v.Scenes[r.PathValue("stream")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		scene.ServeHTTP(w, r)
	})
	mux.HandleFunc("POST /onvif/{stream}/service", func(w http.ResponseWriter, r *http.Request) {
		stream := r.PathValue("stream")
		if _, ok := v.Scenes[stream]; !ok {
			http.NotFound(w, r)
			return
		}
		status, answer := v.answer(stream, "http://"+r.Host+r.URL.Path, http.MaxBytesReader(w, r.Body, 64<<10))
		w.Header().Set("Content-Type", "application/soap+xml; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, soapStart+"<env:Body>"+answer+"</env:Body></env:Envelope>")
	})
	return mux
}

type usernameToken struct{ Username, Password, Nonce, Created string }

func (v *VideoCameras) answer(stream, address string, body io.Reader) (int, string) {
	var request struct {
		Token usernameToken `xml:"Header>Security>UsernameToken"`
		Body  struct {
			Request struct {
				XMLName      xml.Name
				ProfileToken string
			} `xml:",any"`
		}
	}
	if err := xml.NewDecoder(body).Decode(&request); err != nil {
		return http.StatusBadRequest, fmt.Sprintf(soapFault, "ter:WellFormed", "the request is not XML")
	}
	now := time.Now().UTC().Add(clockError)
	operation := request.Body.Request.XMLName.Local
	// These two are open to everybody.
	switch operation {
	case "GetSystemDateAndTime":
		return http.StatusOK, fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime><tt:DateTimeType>Manual</tt:DateTimeType>`+
			`<tt:DaylightSavings>false</tt:DaylightSavings><tt:UTCDateTime><tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>`+
			`<tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date></tt:UTCDateTime></tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`,
			now.Hour(), now.Minute(), now.Second(), now.Year(), now.Month(), now.Day())
	case "GetCapabilities":
		return http.StatusOK, fmt.Sprintf(`<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Device><tt:XAddr>%[1]s</tt:XAddr></tt:Device>`+
			`<tt:Media><tt:XAddr>%[1]s</tt:XAddr><tt:StreamingCapabilities><tt:RTP_RTSP_TCP>true</tt:RTP_RTSP_TCP></tt:StreamingCapabilities></tt:Media>`+
			`</tds:Capabilities></tds:GetCapabilitiesResponse>`, address)
	}
	if !v.accepts(request.Token, now) {
		return http.StatusBadRequest, fmt.Sprintf(soapFault, "ter:NotAuthorized", "Sender not authorized")
	}
	switch operation {
	case "GetDeviceInformation":
		return http.StatusOK, fmt.Sprintf(`<tds:GetDeviceInformationResponse><tds:Manufacturer>cctv-platform</tds:Manufacturer><tds:Model>camsim</tds:Model>`+
			`<tds:FirmwareVersion>1.0</tds:FirmwareVersion><tds:SerialNumber>%s</tds:SerialNumber><tds:HardwareId>none</tds:HardwareId></tds:GetDeviceInformationResponse>`, stream)
	case "GetProfiles":
		return http.StatusOK, fmt.Sprintf(`<trt:GetProfilesResponse><trt:Profiles token="main" fixed="true"><tt:Name>Main stream</tt:Name>`+
			`<tt:VideoEncoderConfiguration token="main"><tt:Name>main</tt:Name><tt:UseCount>1</tt:UseCount><tt:Encoding>H264</tt:Encoding>`+
			`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution><tt:Quality>5</tt:Quality>`+
			`<tt:RateControl><tt:FrameRateLimit>%d</tt:FrameRateLimit><tt:EncodingInterval>1</tt:EncodingInterval><tt:BitrateLimit>1024</tt:BitrateLimit></tt:RateControl>`+
			`<tt:Multicast><tt:Address><tt:Type>IPv4</tt:Type><tt:IPv4Address>0.0.0.0</tt:IPv4Address></tt:Address><tt:Port>0</tt:Port><tt:TTL>1</tt:TTL><tt:AutoStart>false</tt:AutoStart></tt:Multicast>`+
			`<tt:SessionTimeout>PT60S</tt:SessionTimeout></tt:VideoEncoderConfiguration></trt:Profiles></trt:GetProfilesResponse>`,
			pictureWidth, pictureHeight, time.Second/pictureInterval)
	case "GetStreamUri":
		if request.Body.Request.ProfileToken != "main" {
			return http.StatusBadRequest, fmt.Sprintf(soapFault, "ter:InvalidArgVal", "there is no such profile")
		}
		return http.StatusOK, fmt.Sprintf(`<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>rtsp://%s/%s</tt:Uri><tt:InvalidAfterConnect>false</tt:InvalidAfterConnect>`+
			`<tt:InvalidAfterReboot>false</tt:InvalidAfterReboot><tt:Timeout>PT0S</tt:Timeout></trt:MediaUri></trt:GetStreamUriResponse>`, v.RTSPHost, stream)
	}
	return http.StatusBadRequest, fmt.Sprintf(soapFault, "ter:ActionNotSupported", "this camera cannot do that")
}

func (v *VideoCameras) accepts(t usernameToken, now time.Time) bool {
	created, err := time.Parse(time.RFC3339, t.Created)
	if err != nil || now.Sub(created).Abs() > proofAge {
		return false
	}
	nonce, err := base64.StdEncoding.DecodeString(t.Nonce)
	if err != nil {
		return false
	}
	h := sha1.New() //nolint:gosec // see above
	h.Write(nonce)
	h.Write([]byte(t.Created + v.Password))
	proof := base64.StdEncoding.EncodeToString(h.Sum(nil))
	return t.Username == v.User && subtle.ConstantTimeCompare([]byte(proof), []byte(t.Password)) == 1
}

// AnswerDiscovery answers a search for cameras on every network of this machine. The port is that of the Handler.
func (v *VideoCameras) AnswerDiscovery(ctx context.Context, port string) error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	group, ctx := errgroup.WithContext(ctx)
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		conn, err := net.ListenMulticastUDP("udp4", &i, &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702})
		if err != nil {
			return fmt.Errorf("listen for searches on %s: %w", i.Name, err)
		}
		context.AfterFunc(ctx, func() { _ = conn.Close() })
		group.Go(func() error {
			buffer := make([]byte, 64<<10)
			for {
				n, from, err := conn.ReadFromUDP(buffer)
				if errors.Is(err, net.ErrClosed) {
					return nil
				}
				if err != nil {
					return err
				}
				if err := v.answerProbe(ctx, buffer[:n], from, port); err != nil {
					return err
				}
			}
		})
	}
	return group.Wait()
}

func (v *VideoCameras) answerProbe(ctx context.Context, data []byte, from *net.UDPAddr, port string) error {
	var question struct {
		MessageID string    `xml:"Header>MessageID"`
		Probe     *struct{} `xml:"Body>Probe"`
	}
	if err := xml.Unmarshal(data, &question); err != nil || question.Probe == nil {
		return nil //nolint:nilerr // others use this port too
	}
	conn, err := new(net.Dialer).DialContext(ctx, "udp4", from.String())
	if err != nil {
		return err
	}
	defer conn.Close()
	host, _, err := net.SplitHostPort(conn.LocalAddr().String())
	if err != nil {
		return err
	}
	for stream, name := range v.Names {
		address := "http://" + net.JoinHostPort(host, port) + "/onvif/" + stream + "/service"
		id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(stream))
		if _, err := fmt.Fprintf(conn, probeMatch, uuid.NewString(), strings.TrimSpace(question.MessageID), id, url.PathEscape(name), address); err != nil {
			return err
		}
	}
	return nil
}
