package main

import (
	"fmt"
	"os"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "SeedCleaner 退出异常: %v\n", err)
		os.Exit(1)
	}
}
