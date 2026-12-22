package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/onvif"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/sim"
	"github.com/lecorrr/cctv-platform/internal/video"
)

func discoverCameras(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("camera discover", flag.ExitOnError)
	wait := flags.Duration("wait", 3*time.Second, "how long to collect answers")
	_ = flags.Parse(args)
	found, err := onvif.Discover(ctx, *wait)
	if err != nil {
		return err
	}
	for _, f := range found {
		fmt.Printf("%-60s %s (%s)\n", f.Address, f.Name, f.Hardware)
	}
	fmt.Println(len(found), "cameras answered")
	return nil
}

func connectCamera(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("camera connect", flag.ExitOnError)
	camera := flags.String("camera", "", "the name it was registered with")
	device := flags.String("onvif", "", "the address from camera discover, or just a host")
	stream := flags.String("rtsp", "", "the address of the video, for a camera without ONVIF")
	user := flags.String("user", "", "the camera's user; the password is asked for")
	profile := flags.String("profile", "", "the token of a stream; the largest picture when empty")
	anyHost := flags.Bool("any-host", false, "believe the camera when it names another host for its video")
	_ = flags.Parse(args)
	if *camera == "" || (*device == "") == (*stream == "") {
		return errors.New("camera connect needs -camera and either -onvif or -rtsp")
	}
	key, err := cameraKey()
	if err != nil {
		return err
	}
	password := ""
	if *user != "" {
		if password, err = readPassword(); err != nil {
			return err
		}
	}
	var source *url.URL
	if *device != "" {
		source, err = askCamera(ctx, *device, onvif.Options{User: *user, Password: password, AnyHost: *anyHost}, *profile)
	} else {
		source, err = parseStream(*stream)
	}
	if err != nil {
		return err
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	view, err := readLicence(ctx, store)
	if err != nil {
		return err
	}
	if err := view.Allows(licence.Video); err != nil {
		return err
	}
	if err := saveStream(ctx, store, key, *camera, source, *user, password); err != nil {
		return err
	}
	fmt.Printf("%s will be recorded from %s; camera list shows in a few seconds whether it answers\n", *camera, source)
	return nil
}

func parseStream(address string) (*url.URL, error) {
	source, err := url.Parse(address)
	if err != nil || source.Host == "" || source.Scheme != "rtsp" && source.Scheme != "rtsps" {
		return nil, errors.New("-rtsp needs an address like rtsp://192.0.2.10:554/stream")
	}
	if source.User != nil {
		return nil, errors.New("give the user with -user and type the password, so that it does not stay in the shell's history")
	}
	return source, nil
}

// askCamera returns the address of one of the camera's streams.
func askCamera(ctx context.Context, address string, options onvif.Options, token string) (*url.URL, error) {
	device, err := onvif.Connect(ctx, address, options)
	if err != nil {
		return nil, err
	}
	info, err := device.Information(ctx)
	if err != nil {
		return nil, err
	}
	profiles, err := device.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	chosen := 0
	if token != "" {
		chosen = slices.IndexFunc(profiles, func(p onvif.Profile) bool { return p.Token == token })
	}
	fmt.Fprintf(os.Stderr, "%s %s, firmware %s\n", info.Manufacturer, info.Model, info.FirmwareVersion)
	for i, p := range profiles {
		mark := " "
		if i == chosen {
			mark = "*"
		}
		fmt.Fprintf(os.Stderr, "%s %s: %s\n", mark, p.Token, p)
	}
	if chosen < 0 {
		return nil, fmt.Errorf("the camera has no stream %s", token)
	}
	return device.StreamURL(ctx, profiles[chosen])
}

func cameraKey() (*sealed.Key, error) {
	cfg, err := env.ParseAs[struct {
		Secret string `env:"CAMERA_SECRET,required,unset"`
	}]()
	if err != nil {
		return nil, err
	}
	return sealed.NewKey(cfg.Secret, sealed.Cameras)
}

// saveStream keeps the address for people to read and, sealed, the one with the password.
func saveStream(ctx context.Context, store *postgres.Store, key *sealed.Key, camera string, source *url.URL, user, password string) error {
	full := *source
	if user != "" {
		full.User = url.UserPassword(user, password)
	}
	return store.ConnectStream(ctx, actor(), camera, source.String(), func(id uuid.UUID) []byte { return key.Seal(full.String(), id.String()) })
}

func disconnectCamera(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("camera disconnect", flag.ExitOnError)
	camera := flags.String("camera", "", "")
	_ = flags.Parse(args)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.DisconnectStream(ctx, actor(), *camera); err != nil {
		return err
	}
	fmt.Println(*camera, "is no longer recorded")
	return nil
}

func listCameras(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	cameras, err := store.AllCameras(ctx)
	if err != nil {
		return err
	}
	for _, c := range cameras {
		state, address := "no video", ""
		if c.Address != nil {
			judged, since := video.Judge(*c.Online, *c.Since, c.CheckedAt, time.Now())
			address, state = *c.Address, fmt.Sprintf("%-9s since %s", judged, since.Local().Format(time.DateTime))
			switch judged {
			case video.Offline:
				state += ": " + *c.Problem
			case video.Unknown:
				state += ": the recorder has not looked since then"
			}
		}
		fmt.Printf("%-14s %-22s %-48s %s\n", c.Group, c.Name, address, state)
	}
	return nil
}

// demoVideo connects the simulator's cameras in the way that real ones are connected. It leaves those alone that are.
func demoVideo(ctx context.Context, _ []string) error {
	cfg, err := env.ParseAs[struct {
		Host     string `env:"DEMO_CAMERA_HOST,required"`
		Password string `env:"DEMO_CAMERA_PASSWORD,required"`
	}]()
	if err != nil {
		return err
	}
	key, err := cameraKey()
	if err != nil {
		return err
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	registered, err := store.AllCameras(ctx)
	if err != nil {
		return err
	}
	for _, c := range sim.Cameras() {
		isIt := func(r postgres.CameraVideo) bool { return r.Name == c.Name && r.Address != nil }
		if c.Stream == "" || slices.ContainsFunc(registered, isIt) {
			continue
		}
		options := onvif.Options{User: sim.CameraUser, Password: cfg.Password, AnyHost: true}
		source, err := askCamera(ctx, "http://"+cfg.Host+"/onvif/"+c.Stream+"/service", options, "")
		if err != nil {
			return err
		}
		if err := saveStream(ctx, store, key, c.Name, source, options.User, options.Password); err != nil {
			return err
		}
		fmt.Println(c.Name, "is connected:", source)
	}
	return nil
}
