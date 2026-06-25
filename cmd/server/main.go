// Command coinkeep runs the durable game-economy HTTP service.
package main

import (
	"log"

	_ "github.com/go-sql-driver/mysql"
)

func main() {
	// Wired up in the following commits: config -> store -> http server.
	log.Println("coinkeep: starting")
}
