package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/voice"
)

// phoneVoice is hagos phone voice: the key for calls with Hagos, and whether
// they work (internal/voice).
func phoneVoice(args []string) error {
	const usage = `hagos phone voice        show if you can call Hagos, and try the key
hagos phone voice key    save an OpenAI key for calls (typed, or on stdin)
hagos phone voice off    remove the key, so nobody can call
Settings are in [voice] in ~/.config/hagos/config.toml. Run this on the hub.`
	what := ""
	if len(args) > 0 {
		what = args[0]
	}
	if len(args) > 1 {
		return errors.New(usage)
	}

	switch what {
	case "":
		return voiceStatus()
	case "-h", "--help":
		fmt.Println(usage)
		return nil
	case "key":
		fmt.Print("OpenAI key (not shown): ")
		key, err := readHidden(bufio.NewReader(os.Stdin))
		if err != nil {
			fmt.Println()
			return fmt.Errorf("no key was given: %w", err)
		}
		if err := voice.SaveKey(voice.OpenAI, key); err != nil {
			return err
		}
		fmt.Printf("Saved in %s, which only you can read.\n", config.Tilde(voice.KeyFile(voice.OpenAI)))
		return voiceStatus()
	case "off":
		if err := voice.RemoveKey(voice.OpenAI); err != nil {
			return err
		}
		fmt.Println("Calls are off: the OpenAI key is gone from this hub. A call that is on goes on until you hang up.")
		fmt.Println("To stop the key itself, delete it at https://platform.openai.com/api-keys")
		return nil
	}
	return errors.New(usage)
}

// voiceStatus prints what a call would use, after asking the services if the
// key and the models work.
func voiceStatus() error {
	cfg, err := config.Load(nil)
	if err != nil {
		return err
	}
	if err := checkVoice(cfg.Voice); err != nil {
		return err
	}
	used, err := voice.UsedThisMonth()
	if err != nil {
		return err
	}

	v := cfg.Voice
	fmt.Printf("You can call Hagos. The voice is %s, and %s picks the commands.\n", v.Provider, v.Brain)
	fmt.Printf("You have talked %s of %d this month.\n", config.Plural(int(used.Minutes()), "minute"), v.MonthlyMinutes)
	if host, err := tailnetName(); err == nil && phoneServeTarget(host) != "" {
		fmt.Printf("Open https://%s:%d/call.html\n", host, phone.TailPort)
	} else {
		fmt.Println("The call page is a part of the phone app, which is off. Turn it on with: hagos phone")
	}
	return nil
}

// checkVoice asks the voice and the brain if the key and the models work. It
// starts no call, and costs nothing.
func checkVoice(v config.VoiceConfig) error {
	p, err := voice.NewProvider(v)
	if err != nil {
		return err
	}
	b, err := voice.NewBrain(v)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.Check(ctx); err != nil {
		return fmt.Errorf("the voice (%s) does not work: %w", v.Provider, err)
	}
	if err := b.Check(ctx); err != nil {
		return fmt.Errorf("the model that picks the commands (%s) does not work: %w", v.Brain, err)
	}
	return nil
}
