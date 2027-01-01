package main

import (
	"os"

	"github.com/ghostbytestudios/spndr/internal/cli"
	"github.com/ghostbytestudios/spndr/internal/daemon"
	"github.com/ghostbytestudios/spndr/internal/switchyard"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], cli.Options{Switchyard: openSwitchyard}))
}

func openSwitchyard(runtime daemon.Runtime) (daemon.Switchyard, error) {
	service, err := switchyard.New(switchyard.Deps{
		Home:       runtime.Home,
		Port:       runtime.Port,
		Store:      runtime.Store,
		Keys:       runtime.Keys,
		Pricing:    runtime.Pricing,
		Config:     runtime.Config,
		SaveConfig: runtime.SaveConfig,
		Tokens:     runtime.Tokens,
		Publish:    runtime.Publish,
		Log:        runtime.Log,
	})
	if err != nil {
		return nil, err
	}
	return service, nil
}
