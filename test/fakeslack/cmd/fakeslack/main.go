// Command fakeslack runs test/fakeslack as a server, for the kind end to
// end test (test/e2e/run.sh). It is test support: nothing in the product
// imports it.
//
//	fakeslack --listen :8080 --base http://fakeslack.slack-e2e.svc:8080
//
// --base is the URL that the bridge reaches it by; the server hands it
// out in auth.test and apps.connections.open answers use the request's
// own host.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

func main() {
	listen := flag.String("listen", ":8080", "the address to listen on")
	base := flag.String("base", "http://localhost:8080", "the URL the bridge reaches this server by")
	teams := flag.String("teams", "", "serve these workspaces (comma-separated slugs) from one address, by token and under /t/<slug>/ (see fakeslack.Hub)")
	salt := flag.String("team-salt", "", "end the team ids of the --teams workspaces with this text (a second run of a test then has team ids of its own)")
	oauthID := flag.String("oauth-client-id", "", "the client id of the fake Slack app of Add to Slack (the Allow page and oauth.v2.access)")
	oauthSecret := flag.String("oauth-client-secret", strings.TrimSpace(os.Getenv("FAKESLACK_CLIENT_SECRET")), "the client secret of the fake app (default $FAKESLACK_CLIENT_SECRET)")
	eventsURL := flag.String("events-url", "", "where /t/<slug>/control/event posts its signed events (the gateway's /slack/events)")
	signing := flag.String("signing-secret", strings.TrimSpace(os.Getenv("FAKESLACK_SIGNING_SECRET")), "the signing secret of the fake app (default $FAKESLACK_SIGNING_SECRET)")
	flag.Parse()

	var handler http.Handler
	if *teams != "" {
		hub := fakeslack.NewHub(*base)
		hub.SetTeamSalt(*salt)
		hub.SetOAuthApp(*oauthID, *oauthSecret)
		hub.SetEvents(*eventsURL, *signing)
		for _, slug := range strings.Split(*teams, ",") {
			hub.Workspace(strings.TrimSpace(slug))
		}
		handler = hub.Handler()
	} else {
		s := fakeslack.NewHandlerServer()
		s.SetBase(*base)
		s.SetOAuthApp(*oauthID, *oauthSecret)
		s.SetEvents(*eventsURL, *signing)
		handler = s.Handler()
	}
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("fakeslack on %s (base %s)", *listen, *base)
	log.Fatal(srv.ListenAndServe())
}
