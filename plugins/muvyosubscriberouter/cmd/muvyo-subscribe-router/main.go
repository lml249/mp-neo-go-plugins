package main

import (
	"context"
	"log"
	"os"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/plugin"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/sdk"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	env := sdk.LoadEnv()
	hostClient := sdk.NewHostClient(env.HostSocket, env.HostToken)
	p := plugin.New(env, hostClient)
	srv := sdk.NewServer(env, p)

	if err := srv.Run(context.Background()); err != nil {
		log.Printf("[MuvyoSubscribeRouter] server exited with error: %v", err)
		os.Exit(1)
	}
}
