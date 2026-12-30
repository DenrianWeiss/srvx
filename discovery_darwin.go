//go:build darwin && cgo

package srvx

/*
#include <dns_sd.h>
#include <arpa/inet.h>
#include <poll.h>
#include <string.h>
#include <stdlib.h>
#include <stdio.h>

// Use a shared Bonjour connection so all callbacks run on the polling
// goroutine. Only native storage is retained by DNSService APIs.
typedef struct {
    DNSServiceRef ref, lookup, root;
    uint16_t port;
    uint32_t iface;
    char name[256], address[512];
} srvx_entry;
typedef struct {
    DNSServiceRef root, reg, browse;
    char self[64];
    int failed;
    srvx_entry entries[512];
} srvx_browser;

// Bonjour resolves SRV to an interface-scoped host name. Resolve its A
// record on that same interface before handing it to the IP pairing API.
static void addressed(DNSServiceRef sd, DNSServiceFlags flags, uint32_t iface,
    DNSServiceErrorType err,const char *host,const struct sockaddr *addr,
    uint32_t ttl,void *ctx) {
    srvx_entry *e = ctx;
    if (err || !addr || addr->sa_family != AF_INET) return;
    char ip[INET_ADDRSTRLEN], endpoint[64];
    if (!inet_ntop(AF_INET, &((const struct sockaddr_in *)addr)->sin_addr, ip, sizeof(ip))) return;
    snprintf(endpoint,sizeof(endpoint),"%s:%u",ip,(unsigned)e->port);
    if (flags & kDNSServiceFlagsAdd) strlcpy(e->address,endpoint,sizeof(e->address));
    else if (!strcmp(e->address,endpoint)) e->address[0]=0;
}
static void resolved(DNSServiceRef sd, DNSServiceFlags flags, uint32_t iface,
    DNSServiceErrorType err, const char *full, const char *host, uint16_t port,
    uint16_t size, const unsigned char *txt, void *ctx) {
    srvx_entry *e = ctx;
    if (e->lookup) DNSServiceRefDeallocate(e->lookup);
    e->lookup=NULL;
    e->address[0]=0;
    if (err || !host || !port) {
        e->address[0] = 0;
        return;
    }
    e->port=ntohs(port);
    e->lookup=e->root;
    if (DNSServiceGetAddrInfo(&e->lookup,kDNSServiceFlagsShareConnection,iface,
            kDNSServiceProtocol_IPv4,host,addressed,e)) e->lookup=NULL;
}

static void browsed(DNSServiceRef sd, DNSServiceFlags flags, uint32_t iface,
    DNSServiceErrorType err, const char *name, const char *type, const char *domain, void *ctx) {
    srvx_browser *b = ctx;
    if (err) { b->failed = 1; return; }
    if (!strcmp(name, b->self)) return;
    srvx_entry *slot = NULL;
    for (int i=0; i<512; ++i) {
        srvx_entry *e = b->entries+i;
        if (!e->ref) { if (!slot) slot=e; continue; }
        if (e->iface != iface || strcmp(e->name,name)) continue;
        if (!(flags & kDNSServiceFlagsAdd)) {
            if(e->lookup) DNSServiceRefDeallocate(e->lookup);
            DNSServiceRefDeallocate(e->ref);
            memset(e,0,sizeof(*e));
        }
        return;
    }
    if (!slot || !(flags & kDNSServiceFlagsAdd)) return;
    slot->iface = iface;
    strlcpy(slot->name,name,sizeof(slot->name));
    slot->root = slot->ref = b->root;
    if (DNSServiceResolve(&slot->ref,kDNSServiceFlagsShareConnection,iface,
            name,type,domain,resolved,slot)) slot->ref=NULL;
}

static void registered(DNSServiceRef sd, DNSServiceFlags flags, DNSServiceErrorType err,
    const char *name, const char *type, const char *domain, void *ctx) {
    srvx_browser *b=ctx;
    if (err) b->failed=1;
    else strlcpy(b->self,name,sizeof(b->self));
}

static int srvx_start(srvx_browser *b,const char *label,uint16_t port, const void *txt, uint16_t size) {
    if (DNSServiceCreateConnection(&b->root)) return -1;
    strlcpy(b->self,label,sizeof(b->self));
    b->reg=b->browse=b->root;
    if (DNSServiceRegister(&b->reg,kDNSServiceFlagsShareConnection,0,label,
        "_srvx._tcp","local.",NULL,htons(port),size,txt,registered,b)) return -1;
    return DNSServiceBrowse(&b->browse,kDNSServiceFlagsShareConnection,0,
        "_srvx._tcp","local.",browsed,b);
}

static int srvx_poll(srvx_browser *b) {
    struct pollfd p={DNSServiceRefSockFD(b->root),POLLIN,0};
    if (p.fd < 0) return -1;
    int r=poll(&p,1,500);
    if (r<=0) return r;
    if (!(p.revents & POLLIN) || DNSServiceProcessResult(b->root) || b->failed) return -1;
    return 1;
}
static void srvx_stop(srvx_browser *b) {
    if (b->root) DNSServiceRefDeallocate(b->root);
    free(b);
}
*/
import "C"

import (
	"time"
	"unsafe"
)

func (n *Node) systemDiscovery(label string, port uint16) bool {
	b := (*C.srvx_browser)(C.calloc(1, C.sizeof_srvx_browser))
	if b == nil {
		return false
	}
	defer C.srvx_stop(b)
	name := C.CString(label)
	defer C.free(unsafe.Pointer(name))
	n.mu.Lock()
	txt := discoveryTXT(n.quicListener != nil)
	n.mu.Unlock()
	if C.srvx_start(b, name, C.uint16_t(port), unsafe.Pointer(&txt[0]), C.uint16_t(len(txt))) != 0 {
		return false
	}
	var refresh time.Time
	for {
		select {
		case <-n.closed:
			return true
		default:
		}
		result := C.srvx_poll(b)
		if result < 0 {
			return false
		}
		if result == 0 && time.Now().Before(refresh) {
			continue
		}
		refresh = time.Now().Add(15 * time.Second)
		for i := range b.entries {
			addr := &b.entries[i].address[0]
			if *addr != 0 {
				n.candidate(C.GoString(addr))
			}
		}
	}
}
