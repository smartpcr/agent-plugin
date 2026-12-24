@story-harness:DSH-M5 @phase-live-sharing-translation-and-remaining-ui @stage-read-only-live-session-share @setup-inline
Feature: Read only live session share
  Stage 10.1 of harness:DSH-M5 (M5-TC-41, M5-TC-42, P-42, P-205). The owner invites
  one person to watch one live session: that person reads it, changes nothing, and
  loses access when the share ends.

  Scenario: Viewer access table (M5-TC-41)
    Given the composed web product with sessions "shared" and "other" and a live share of "shared" joined by a viewer
    When the viewer requests every registered route, with the host's Origin and the viewer's form token
    Then exactly the five viewer operations are served, on the shared session only
    And every other route that needs a principal is refused with 403 "access/denied"
    And the access table equals its golden "viewer_access.golden" byte for byte
    And the viewer reads the attachment the shared transcript references
    And the viewer is refused an attachment another session references, one no message references and an unknown one, all alike
    And a new route under each rule refuses the viewer before its handler runs, and serves the owner

  Scenario: A viewer of a real host reads the shared session and is refused everything else (M5-TC-41)
    Given a home seeded with sessions "shared" and "other" and three attachments
    And a real dsh web process on that home with session sharing on
    And the owner has a workspace and a live share of "shared", which a viewer has joined over HTTP
    When the viewer opens the session, reads its history and follows it from its first record
    Then the follow stream delivers the messages seeded after that record
    And the viewer reads the attachment the shared session references, and its share status
    When the viewer requests every other route on the shared session, the other session and the owner's workspace, with the stream open
    Then every one of those requests is refused with 403 "access/denied", stopping the product and signing out included
    And exactly the five viewer operations are served, on the shared session only
    And the other session's attachment and the unreferenced one are refused through the shared session
    And the process still runs, the stream is still open and the viewer still opens the session
    And the owner's history of both sessions and the configuration layers are byte-identical to before

  Scenario: The stream hub gives a viewer nothing under an admitted rule (P-42 (2))
    Given a stream hub with a source "admitted" under the Admitted rule and a source "granted" under an On rule
    And an access policy that lets a share viewer and a guest use the source "granted"
    When the share viewer and the guest each open a stream and the hub re-checks access
    Then the source "admitted" was opened for the guest only and wrote nothing to the viewer
    And the viewer keeps the source "granted" and an open stream, and the guest keeps both sources
    When each opens a stream whose own rule is Admitted and the hub re-checks access again
    Then the viewer's new stream ends as revoked with the event "revoked" last
    And the guest's new stream and both first streams stay open

  Scenario: A viewer is refused every admitted route and changes nothing (M5-TC-41, P-42 (2))
    Given the composed web product with a live share of "shared" that a viewer follows
    And the owner and the viewer each have stored preferences
    When the viewer requests each admitted route:
      | route                 |
      | auth.sign-out         |
      | keys.rebind           |
      | nav.entries           |
      | side.entries          |
      | ui.appearance         |
      | ui.frame.dsh-terminal |
      | ui.keymap             |
      | ui.shortcuts          |
    Then each is refused with 403 "access/denied"
    And the stored preferences, the shared session and the configuration layers are byte-identical to before
    And the viewer still follows the session
    When session sharing is unloaded and a share viewer signed in by the test sets its appearance
    Then that request is refused with 403 "access/denied" and changes nothing
    And the owner's same requests succeed and are stored

  Scenario: Shared session marked in the session list
    Given the session list of the nav golden "list.golden" and a list of the two sessions "s1" and "s2"
    When the lists render for the owner without session sharing composed
    Then the nav golden's list equals "list.golden" byte for byte
    When the lists render for the owner with session sharing composed and a live share of "s1"
    Then the list of two sessions equals its golden "nav_share_mark.golden" byte for byte
    And only the row of "s1" differs, by the mark alone
    And the nav golden's list, whose sessions are not shared, still equals "list.golden" byte for byte

  Scenario: Invite used once and expires (M5-TC-42)
    Given a share registry on a fake clock with invitations "first", "in time" and "late"
    When "first" is redeemed twice
    Then the first redemption joins its share and the second fails with "share/invite"
    When 15 minutes pass less one nanosecond
    Then "in time" can still be redeemed
    When one nanosecond passes
    Then redeeming "late" fails with "share/invite" and its share has ended as "invite-lapsed"

  Scenario: Share ends on time and the cap holds (M5-TC-42)
    Given 8 live shares of 1 hour on a fake clock, each with an open viewer stream
    When the owner creates a ninth share
    Then it is refused with "share/limit", naming the cap of 8
    And the 8 shares and their streams are as they were
    When 1 hour passes less one nanosecond
    Then every viewer stream is still open
    When one nanosecond passes
    Then every viewer stream has closed as revoked
    And each of the 8 audit rows records "expired" at its share's end

  Scenario: A restart ends every share and a second stop changes nothing (M5-TC-42)
    Given a home seeded with sessions "shared" and "other" and three attachments
    And a real dsh web process on that home with session sharing on
    And the owner has a workspace and two live shares A and B of "shared", each joined over HTTP, A by the viewer
    When the viewer opens the session, reads its history and follows it from its first record
    Then the follow stream delivers the messages seeded after that record
    And the viewer reads the attachment the shared session references, and its share status
    When the viewer requests every other route on the shared session, the other session and the owner's workspace, with the stream open
    Then every one of those requests is refused with 403 "access/denied", stopping the product and signing out included
    And exactly the five viewer operations are served, on the shared session only
    And the other session's attachment and the unreferenced one are refused through the shared session
    And the process still runs, the stream is still open and the viewer still opens the session
    And the owner's history of both sessions and the configuration layers are byte-identical to before
    When the owner stops share A twice
    Then both stops answer the same and A's audit row keeps its first end as "stopped"
    And the stop ended the follow stream the viewer of A held as revoked
    When the process ends with B live and a second one starts on the same home and port
    Then the owner's list of live shares is empty
    And B's audit row records "host-stopped" and A's is unchanged
    And B's old viewer cookie answers 401 for the session page
    And B's invitation link shows the one refusal page

  Scenario: Second browser watches read-only (M5-TC-41)
    Given the composed web product with a live session and two Chrome profiles
    When the owner shares the session from its page and the second profile redeems the invitation
    Then the second browser shows new transcript events without a reload
    And its page holds none of these controls, each of which the owner's page has:
      | control         |
      | #composer-text  |
      | form            |
      | #theme-menu     |
      | #keymap-open    |
      | #share-action   |
      | [data-share-stop] |
      | dsh-notify      |
    And its page holds no sign-out and no address the host refuses to the viewer
    And its console shows no error

  Scenario: A package that sends nothing may say so (P-205 (1), (2))
    Given an in-memory graph with one dialer at a time and its census entry
    When the census check and the sender check read each entry:
      | entry         | package                 | also imports                | supply                              |
      | true claim    | internal/x/view         |                             | never dials: inbound routes         |
      | no reason     | internal/x/view         |                             | never dials:                        |
      | not at start  | internal/x/view         |                             | inbound routes; never dials: a view |
      | dialer 1      | internal/x/view         | crypto/tls                  | never dials: inbound routes         |
      | dialer 2      | internal/x/view         | net                         | never dials: inbound routes         |
      | dialer 3      | internal/x/view         | net/http/httputil           | never dials: inbound routes         |
      | dialer 4      | internal/x/view         | net/rpc                     | never dials: inbound routes         |
      | dialer 5      | internal/x/view         | net/smtp                    | never dials: inbound routes         |
      | dialer 6      | internal/x/view         | golang.org/x/net/http2      | never dials: inbound routes         |
      | dialer 7      | internal/x/view         | golang.org/x/net/proxy      | never dials: inbound routes         |
      | dialer 8      | internal/x/view         | golang.org/x/net/websocket  | never dials: inbound routes         |
      | outside x     | internal/session/upload |                             | never dials: inbound routes         |
    Then the entry "true claim" passes both checks
    And every other entry gives exactly one violation in each check, naming its package
    And the entries cover every dial package besides "net/http"
    And the violation of "outside x" lists the 13 permit kinds

  Scenario: A true never-dials claim passes the source check (P-205 (3))
    Given an in-memory source tree with an unrelated package and "internal/x/view", which claims "never dials: inbound routes"
    When the source check reads the tree with only "view.go"
    Then it gives no violation
    When the source check reads the tree with "view.go" and a "view_test.go" that names http.Client
    Then it gives no violation
    When the source check reads the tree with only "view_test.go"
    Then it gives exactly one violation, naming "internal/x/view"
    When the source check reads the tree without the package's directory
    Then it gives exactly one violation, naming "internal/x/view"

  Scenario: Each forbidden import and name fails a never-dials claim (P-205 (3))
    Given an in-memory source tree with an unrelated package and "internal/x/view", which claims "never dials: inbound routes"
    When the source check reads the tree with "view.go" and each of these files in turn:
      | tag     | import                                | uses                       | refused                            |
      |         | _ "crypto/tls"                        |                            | crypto/tls                         |
      |         | _ "net"                               |                            | net                                |
      |         | _ "net/http/httputil"                 |                            | net/http/httputil                  |
      |         | _ "net/rpc"                           |                            | net/rpc                            |
      |         | _ "net/smtp"                          |                            | net/smtp                           |
      |         | _ "golang.org/x/net/http2"            |                            | golang.org/x/net/http2             |
      |         | _ "golang.org/x/net/proxy"            |                            | golang.org/x/net/proxy             |
      |         | _ "golang.org/x/net/websocket"        |                            | golang.org/x/net/websocket         |
      |         | _ "<harness>/internal/util/egress"    |                            | <harness>/internal/util/egress     |
      |         | _ "<harness>/internal/llm/transport"  |                            | <harness>/internal/llm/transport   |
      |         | _ "<harness>/internal/host/wsconn"    |                            | <harness>/internal/host/wsconn     |
      | special | _ "<harness>/internal/util/egress"    |                            | <harness>/internal/util/egress     |
      | special | _ "net"                               |                            | net                                |
      |         | . "net/http"                          | Handler                    | a dot import of net/http           |
      |         | "net/http"                            | *http.Client               | net/http.Client                    |
      |         | "net/http"                            | *http.Transport            | net/http.Transport                 |
      |         | "net/http"                            | *http.Response             | net/http.Response                  |
      |         | "net/http"                            | = http.NewRequest          | net/http.NewRequest                |
      |         | "net/http"                            | = http.NewRequestWithContext | net/http.NewRequestWithContext   |
      |         | web "net/http"                        | web.RoundTripper           | net/http.RoundTripper              |
      |         | "net/http"                            | = http.DefaultClient       | net/http.DefaultClient             |
      |         | "net/http"                            | = http.DefaultTransport    | net/http.DefaultTransport          |
      |         | "net/http"                            | = http.Get                 | net/http.Get                       |
      |         | "net/http"                            | = http.Head                | net/http.Head                      |
      |         | "net/http"                            | = http.Post                | net/http.Post                      |
      |         | "net/http"                            | = http.PostForm            | net/http.PostForm                  |
    Then each of the 26 files gives exactly one violation, naming "internal/x/view" and what is refused
    And the "net/http.Client" file gives the same violation when the claim also names "permit:translation"

  Scenario: A tagged dial import in a package of the default graph is found (P-205 (3))
    Given "internal/x/view" imports only "net/http" in the dsh graph and also "net" in a tagged graph
    And its census entry is "never dials: inbound routes"
    When the census check reads the dsh graph and the sender check reads both graphs
    Then neither gives a violation
    When the source check reads the tree with "view.go" and a tagged file that imports "net"
    Then it gives exactly one violation, naming "internal/x/view" and "net"
    When the source check reads the tree with only "view.go"
    Then it gives no violation

  Scenario: The committed census holds under the new rule (P-205 (3), (4))
    Given the head of the stage's pull request 918, with origin/main fetched
    When the census and sender tests of internal/archtest run uncached on this checkout
    Then they exit 0 and none is skipped
    When the pull request's change of the egress census is read against origin/main
    Then "internal/x/sessionshare" is the only entry added, and no other entry is changed or removed
    And its supply starts with "never dials:" and holds no "permit:", at the pull request's head and on this checkout
