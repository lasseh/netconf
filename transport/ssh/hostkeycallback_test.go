package ssh

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/carlmjohnson/be"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// notTrustedError is what a callback of a test refuses a key with.
type notTrustedError struct{ fingerprint string }

func (e *notTrustedError) Error() string { return "not trusted: " + e.fingerprint }

// recorder is a callback that keeps what it was asked, and answers with
// err once it has accepted the first accepts keys.
type recorder struct {
	mu      sync.Mutex
	hosts   []string
	keys    []ssh.PublicKey
	accepts int
	err     error
}

func (r *recorder) check(hostname string, _ net.Addr, key ssh.PublicKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts = append(r.hosts, hostname)
	r.keys = append(r.keys, key)
	if len(r.keys) <= r.accepts {
		return nil
	}
	return r.err
}

// changingKey is a host key that becomes another one, as on a device that got a
// new key while a session is up.
type changingKey struct {
	first, then ssh.Signer
	changed     atomic.Bool
}

func (k *changingKey) now() ssh.Signer {
	if k.changed.Load() {
		return k.then
	}
	return k.first
}

func (k *changingKey) PublicKey() ssh.PublicKey { return k.now().PublicKey() }

func (k *changingKey) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	return k.now().Sign(rand, data)
}

// A program that keeps the host keys of its devices itself, in a database
// that learns a key on first contact, checks the key with a callback of its
// own.  WithHostKeyCallback runs that callback in place of the known hosts.
func TestDialHost_HostKeyCallback(t *testing.T) {
	// nothing to find: no home with known hosts, no agent
	noHome := func(t *testing.T) {
		t.Helper()
		t.Setenv("HOME", t.TempDir())
		t.Setenv("SSH_AUTH_SOCK", "")
	}

	// the callback is what decides, and no known_hosts file is read: there is
	// none, and the dial does not fail over it
	t.Run("the callback accepts", func(t *testing.T) {
		noHome(t)
		srv := newTestServer(t)
		srv.Serve(greet)
		host, port := hostPort(t, srv.Addr())
		var rec recorder

		tr, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check))
		be.NilErr(t, err)
		readGreeting(t, tr)
		be.NilErr(t, tr.Close())

		be.Equal(t, 1, len(rec.keys))
		be.Equal(t, string(srv.hostKey.Marshal()), string(rec.keys[0].Marshal()))
		be.Equal(t, srv.Addr(), rec.hosts[0])
	})

	// its error is what the dial fails with, for the caller to find again
	t.Run("the callback refuses", func(t *testing.T) {
		noHome(t)
		srv := newTestServer(t)
		srv.Serve(greet)
		host, port := hostPort(t, srv.Addr())
		rec := recorder{err: &notTrustedError{fingerprint: "SHA256:test"}}

		_, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check))
		be.Nonzero(t, err)
		var refused *notTrustedError
		be.True(t, errors.As(err, &refused))
		be.Equal(t, "SHA256:test", refused.fingerprint)
		be.False(t, errors.Is(err, ErrAuth))
	})

	// The callback is asked again at a rekey with another key, and its error
	// there ends the session: what reading from the transport fails with
	// wraps it.
	t.Run("the callback refuses at a rekey", func(t *testing.T) {
		noHome(t)
		srv := newTestServer(t)
		hostKey := &changingKey{first: newSigner(t), then: newSigner(t)}
		srv.config = &ssh.ServerConfig{NoClientAuth: true}
		srv.config.AddHostKey(hostKey)
		srv.Serve(greet)
		host, port := hostPort(t, srv.Addr())
		rec := recorder{accepts: 1, err: &notTrustedError{fingerprint: "SHA256:rekey"}}

		tr, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check),
			WithClientConfig(func(c *ssh.ClientConfig) { c.RekeyThreshold = rekeyThreshold }))
		be.NilErr(t, err)
		defer func() { _ = tr.Close() }()
		readGreeting(t, tr)
		hostKey.changed.Store(true)

		// what goes past the threshold has the client start a key exchange
		within(t, "the write", func() {
			if w, err := tr.MsgWriter(); err == nil {
				_, _ = w.Write(make([]byte, 4*rekeyThreshold))
				_ = w.Close()
			}
		})
		var readErr error
		within(t, "the read", func() {
			r, err := tr.MsgReader()
			if err == nil {
				_, err = io.ReadAll(r)
			}
			readErr = err
		})

		var refused *notTrustedError
		be.True(t, errors.As(readErr, &refused))
		be.Equal(t, "SHA256:rekey", refused.fingerprint)
		be.Equal(t, 2, len(rec.keys))
		be.Equal(t, rec.hosts[0], rec.hosts[1])
		be.Equal(t, string(hostKey.first.PublicKey().Marshal()), string(rec.keys[0].Marshal()))
		be.Equal(t, string(hostKey.then.PublicKey().Marshal()), string(rec.keys[1].Marshal()))
	})

	// a known_hosts file that says otherwise has no say
	t.Run("no known hosts are read for the device", func(t *testing.T) {
		home, _ := sshHome(t)
		srv := newTestServer(t)
		srv.Serve(greet)
		host, port := hostPort(t, srv.Addr())
		trust(t, home, srv.Addr(), newKey(t))
		var rec recorder

		tr, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check))
		be.NilErr(t, err)
		be.NilErr(t, tr.Close())
		be.Equal(t, 1, len(rec.keys))
	})

	// refused dials with opts, for a dial that has to fail before it
	// connects, and reports whether a connection was asked for.
	refused := func(opts ...DialOption) (dialed bool, err error) {
		opts = append(opts, WithUser("admin"), WithPassword("secret"),
			WithDialer(func(context.Context, string, string) (net.Conn, error) {
				dialed = true
				return nil, errors.New("nothing is dialed in this test")
			}))
		_, err = DialHost(t.Context(), "switch1.example.net", opts...)
		return dialed, err
	}

	// One check of the device, said once: a callback next to another check
	// would leave one of them without a say.
	t.Run("together with another host key check", func(t *testing.T) {
		var rec recorder

		for name, tc := range map[string]struct {
			opts []DialOption
			want string
		}{
			"WithHostKey after":             {[]DialOption{WithHostKeyCallback(rec.check), WithHostKey(newKey(t))}, "WithHostKey"},
			"WithHostKey before":            {[]DialOption{WithHostKey(newKey(t)), WithHostKeyCallback(rec.check)}, "WithHostKey"},
			"WithHostKey with no key":       {[]DialOption{WithHostKeyCallback(rec.check), WithHostKey()}, "WithHostKey"},
			"WithInsecureIgnoreHostKey":     {[]DialOption{WithInsecureIgnoreHostKey(), WithHostKeyCallback(rec.check)}, "WithInsecureIgnoreHostKey"},
			"WithInsecureIgnoreHostKey too": {[]DialOption{WithHostKeyCallback(rec.check), WithInsecureIgnoreHostKey()}, "WithInsecureIgnoreHostKey"},
		} {
			t.Run(name, func(t *testing.T) {
				noHome(t)
				dialed, err := refused(tc.opts...)
				be.Nonzero(t, err)
				be.In(t, "WithHostKeyCallback cannot be combined with "+tc.want, err.Error())
				be.False(t, dialed)
			})
		}
		be.Equal(t, 0, len(rec.keys))
	})

	// a callback that is nil is no check, and not a dial without one
	t.Run("a nil callback", func(t *testing.T) {
		noHome(t)
		dialed, err := refused(WithHostKeyCallback(nil))
		be.Nonzero(t, err)
		be.In(t, "WithHostKeyCallback was given a nil callback", err.Error())
		be.False(t, dialed)
	})

	// The callback is for the device.  A jump host is checked against the
	// known hosts as ever, and the callback never sees its key.
	t.Run("a jump host is not the device", func(t *testing.T) {
		home, _ := sshHome(t)

		device := newTestServer(t)
		device.Serve(greet)
		host, port := hostPort(t, device.Addr())

		// the known hosts have one jump host in them, and not the device
		jumpAddr, _ := newJump(t, home)

		// a jump host nobody knows is refused over its key, though the
		// callback takes every key it is shown
		unknown := newTestServer(t)
		serveJump(unknown)
		var rec recorder
		_, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check), WithProxyJump(unknown.Addr()))
		var keyErr *knownhosts.KeyError
		be.True(t, errors.As(err, &keyErr))
		be.Equal(t, 0, len(keyErr.Want))
		be.In(t, "jump host", err.Error())
		be.Equal(t, 0, len(rec.keys))

		// the one that is known lets the dial through, and the callback is
		// asked about the device alone
		tr, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check), WithProxyJump(jumpAddr))
		be.NilErr(t, err)
		readGreeting(t, tr)
		be.NilErr(t, tr.Close())
		be.Equal(t, 1, len(rec.keys))
		be.Equal(t, string(device.hostKey.Marshal()), string(rec.keys[0].Marshal()))
	})

	// WithKnownHosts names the known hosts of the jump hosts, and the device
	// is not checked against them.
	t.Run("WithKnownHosts is for the jump hosts", func(t *testing.T) {
		sshHome(t)

		device := newTestServer(t)
		device.Serve(greet)
		host, port := hostPort(t, device.Addr())

		// the file has the jump host, which ~/.ssh/known_hosts does not, and
		// another key for the device
		jump := newTestServer(t)
		serveJump(jump)
		known := filepath.Join(t.TempDir(), "known_hosts")
		be.NilErr(t, os.WriteFile(known, []byte(
			knownhosts.Line([]string{knownhosts.Normalize(jump.Addr())}, jump.hostKey)+"\n"+
				knownhosts.Line([]string{knownhosts.Normalize(device.Addr())}, newKey(t))+"\n"), 0o600))

		var rec recorder
		tr, err := DialHost(t.Context(), host, WithPort(port), WithUser("admin"), WithPassword(""),
			WithHostKeyCallback(rec.check), WithKnownHosts(known), WithProxyJump(jump.Addr()))
		be.NilErr(t, err)
		readGreeting(t, tr)
		be.NilErr(t, tr.Close())
		be.Equal(t, 1, len(rec.keys))
		be.Equal(t, string(device.hostKey.Marshal()), string(rec.keys[0].Marshal()))
	})
}
