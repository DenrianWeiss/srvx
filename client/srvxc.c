#if defined(__linux__) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE
#endif
#if !defined(_POSIX_C_SOURCE)
#define _POSIX_C_SOURCE 200809L
#endif
#include "srvx.h"

#include <errno.h>
#include <fcntl.h>

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#ifndef _WIN32_WINNT
#define _WIN32_WINNT 0x0601
#endif
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <bcrypt.h>
#include <sddl.h>
#include <shlobj.h>
#include <io.h>
typedef SRWLOCK client_lock;
static int lock_init(client_lock *lock) { InitializeSRWLock(lock); return 0; }
#define lock_enter AcquireSRWLockExclusive
#define lock_leave ReleaseSRWLockExclusive
#define lock_destroy(lock) ((void)(lock))
#define close_fd _close
#define copy_string _strdup
#else
#if defined(__APPLE__) || defined(__linux__)
#include <sys/mman.h>
#include <sys/stat.h>
#endif
#include <pthread.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>
typedef pthread_mutex_t client_lock;
static int lock_init(client_lock *lock) { return pthread_mutex_init(lock, NULL); }
#define lock_enter pthread_mutex_lock
#define lock_leave pthread_mutex_unlock
#define lock_destroy pthread_mutex_destroy
#define close_fd close
#define copy_string strdup
#endif

#define MAX_CONTROL (1024u * 1024u)
#define MAX_ITEMS 8192u
#define MAX_DEPTH 16u

struct srvx_client {
    int fd;
    char *endpoint;
    char *app;
    uint32_t id;
    client_lock lock;
    int broken;
};

struct srvx_channel {
    int fd;
    char *peer;
    char *mode;
    char *transport;
    size_t remaining;
    size_t send_limit;
    unsigned char *slot;
    int ring;
    uint32_t cursor;
    unsigned char *rx;
    uint32_t rx_cursor, batch;
    int rx_frame;
};

struct srvx_value {
    srvx_kind kind;
    uint64_t number;
    char *string;
    size_t count;
    struct srvx_value **items;
};

typedef struct {
    unsigned char *bytes;
    size_t size;
    size_t capacity;
} encoder;

typedef struct {
    int fd;
    size_t remaining;
} decoder;

#ifdef _MSC_VER
#define SRVX_TLS __declspec(thread)
#else
#define SRVX_TLS _Thread_local
#endif
static SRVX_TLS char last_code[64];
static SRVX_TLS char last_message[256];

static int fail(const char *code, const char *message) {
    snprintf(last_code, sizeof last_code, "%s", code);
    snprintf(last_message, sizeof last_message, "%s", message);
    return -1;
}

const char *srvx_error_code(void) { return last_code; }
const char *srvx_error_message(void) { return last_message; }
void srvx_free(void *data) { free(data); }

#ifdef _WIN32
#include "windows.inc"
#else
static int read_all(int fd, void *buffer, size_t size) {
    unsigned char *p = buffer;
    while (size) {
        ssize_t count = read(fd, p, size);
        if (count < 0 && errno == EINTR) continue;
        if (count < 0) return fail("IO", strerror(errno));
        if (count == 0) return fail("CLOSED", "the connection was closed");
        p += count;
        size -= (size_t)count;
    }
    return 0;
}

static int write_all(int fd, const void *buffer, size_t size) {
    const unsigned char *p = buffer;
#ifdef MSG_NOSIGNAL
    const int flags = MSG_NOSIGNAL;
#else
    const int flags = 0;
#endif
    while (size) {
        ssize_t count = send(fd, p, size, flags);
        if (count < 0 && errno == EINTR) continue;
        if (count < 0) return fail("IO", strerror(errno));
        if (count == 0) return fail("CLOSED", "the connection was closed");
        p += count;
        size -= (size_t)count;
    }
    return 0;
}

static int configure_socket(int fd) {
    int flags = fcntl(fd, F_GETFD);
    if (flags < 0 || fcntl(fd, F_SETFD, flags | FD_CLOEXEC) < 0) {
        return fail("IO", strerror(errno));
    }
#ifdef SO_NOSIGPIPE
    const int enabled = 1;
    if (setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &enabled, sizeof enabled) < 0) {
        return fail("IO", strerror(errno));
    }
#endif
    return 0;
}

#endif

static int encode_bytes(encoder *out, const void *src, size_t size) {
    if (size > MAX_CONTROL - out->size) return fail("LIMIT", "control message is too large");
    if (out->size + size > out->capacity) {
        size_t next = out->capacity ? out->capacity : 64;
        while (next < out->size + size) next *= 2;
        unsigned char *bytes = realloc(out->bytes, next);
        if (!bytes) return fail("MEMORY", "control buffer allocation failed");
        out->bytes = bytes;
        out->capacity = next;
    }
    if (size) memcpy(out->bytes + out->size, src, size);
    out->size += size;
    return 0;
}

static int encode_byte(encoder *out, unsigned char byte) {
    return encode_bytes(out, &byte, 1);
}

static int encode_integer(encoder *out, unsigned char marker, uint64_t value, size_t width) {
    unsigned char bytes[9] = {marker};
    for (size_t i = width; i > 0; --i) {
        bytes[i] = (unsigned char)value;
        value >>= 8;
    }
    return encode_bytes(out, bytes, width + 1);
}

static int encode_uint(encoder *out, uint64_t value) {
    if (value < 128) return encode_byte(out, (unsigned char)value);
    return encode_integer(out, 0xcf, value, 8);
}

static int encode_string(encoder *out, const char *str) {
    if (!str) return fail("INVALID_ARGUMENT", "string argument is null");
    size_t size = strlen(str);
    if (size > MAX_CONTROL) return fail("LIMIT", "string is too large");
    int status = size < 32 ? encode_byte(out, (unsigned char)(0xa0u + size))
                           : encode_integer(out, 0xdb, size, 4);
    if (status) return status;
    return encode_bytes(out, str, size);
}

static int encode_request(encoder *out, uint32_t id, const char *method, const srvx_arg *args, size_t count) {
    if (count > MAX_ITEMS) return fail("LIMIT", "too many parameters");
    if (encode_byte(out, 0x94) || encode_uint(out, 0) ||
        encode_uint(out, id) || encode_string(out, method)) return -1;
    if (!count) return encode_byte(out, 0x90);
    if (encode_byte(out, 0x91) || encode_integer(out, 0xde, count, 2)) return -1;
    for (size_t i = 0; i < count; ++i) {
        if (encode_string(out, args[i].key)) return -1;
        int status;
        switch (args[i].kind) {
        case SRVX_STRING:
            status = encode_string(out, args[i].string);
            break;
        case SRVX_UINT:
            status = encode_uint(out, args[i].number);
            break;
        case SRVX_BOOL:
            status = encode_byte(out, args[i].number ? 0xc3 : 0xc2);
            break;
        case SRVX_NIL:
            status = encode_byte(out, 0xc0);
            break;
        default:
            return fail("INVALID_ARGUMENT", "unsupported parameter kind");
        }
        if (status) return status;
    }
    return 0;
}

void srvx_value_free(srvx_value *value) {
    if (!value) return;
    if (value->items) {
        size_t count = value->kind == SRVX_MAP ? 2 * value->count : value->count;
        for (size_t i = 0; i < count; ++i) srvx_value_free(value->items[i]);
    }
    free(value->items);
    free(value->string);
    free(value);
}

srvx_kind srvx_value_kind(const srvx_value *value) { return value ? value->kind : SRVX_NIL; }
const char *srvx_value_string(const srvx_value *value) { return srvx_value_kind(value) == SRVX_STRING ? value->string : NULL; }
uint64_t srvx_value_uint(const srvx_value *value) { return srvx_value_kind(value) == SRVX_UINT ? value->number : 0; }
int srvx_value_bool(const srvx_value *value) { return srvx_value_kind(value) == SRVX_BOOL && value->number != 0; }
size_t srvx_value_count(const srvx_value *value) { return value ? value->count : 0; }

const srvx_value *srvx_value_at(const srvx_value *value, size_t index) {
    if (srvx_value_kind(value) != SRVX_ARRAY || index >= value->count) return NULL;
    return value->items[index];
}

const srvx_value *srvx_value_get(const srvx_value *value, const char *key) {
    if (srvx_value_kind(value) != SRVX_MAP || !key) return NULL;
    for (size_t i = 0; i < value->count; ++i) {
        const char *candidate = srvx_value_string(value->items[2*i]);
        if (candidate && !strcmp(candidate, key)) return value->items[2*i+1];
    }
    return NULL;
}

static int decode_bytes(decoder *in, void *dst, size_t size) {
    if (size > in->remaining) return fail("LIMIT", "response exceeds size limit");
    in->remaining -= size;
    return read_all(in->fd, dst, size);
}

static int decode_integer(decoder *in, size_t width, uint64_t *result) {
    unsigned char bytes[8];
    if (decode_bytes(in, bytes, width)) return -1;
    *result = 0;
    for (size_t i = 0; i < width; ++i) *result = (*result << 8) | bytes[i];
    return 0;
}

static srvx_value *decode_value(decoder *in, size_t depth) {
    if (depth > MAX_DEPTH) {
        fail("LIMIT", "response exceeds nesting limit");
        return NULL;
    }
    unsigned char marker;
    if (decode_bytes(in, &marker, 1)) return NULL;
    srvx_value *value = calloc(1, sizeof *value);
    if (!value) {
        fail("MEMORY", "response allocation failed");
        return NULL;
    }
    size_t width = 0;
    uint64_t number = 0;
    if (marker < 0x80) {
        value->kind = SRVX_UINT;
        value->number = marker;
    } else if (marker < 0xa0) {
        value->kind = marker < 0x90 ? SRVX_MAP : SRVX_ARRAY;
        number = marker & 15;
    } else if (marker < 0xc0) {
        value->kind = SRVX_STRING;
        number = marker & 31;
    } else if (marker == 0xc0) {
        value->kind = SRVX_NIL;
    } else if (marker == 0xc2 || marker == 0xc3) {
        value->kind = SRVX_BOOL;
        value->number = marker == 0xc3;
    } else if (marker >= 0xcc && marker <= 0xcf) {
        value->kind = SRVX_UINT;
        width = (size_t)1 << (marker - 0xcc);
    } else if (marker >= 0xd9 && marker <= 0xdb) {
        value->kind = SRVX_STRING;
        width = (size_t)1 << (marker - 0xd9);
    } else if (marker >= 0xdc && marker <= 0xdf) {
        value->kind = marker < 0xde ? SRVX_ARRAY : SRVX_MAP;
        width = (size_t)2 << (marker & 1);
    } else {
        fail("PROTOCOL", "unsupported MessagePack type");
        goto invalid;
    }
    if (width && decode_integer(in, width, &number)) goto invalid;
    if (value->kind == SRVX_UINT && width) value->number = number;
    if (value->kind == SRVX_STRING) {
        if (number > in->remaining) {
            fail("LIMIT", "string exceeds response size limit");
            goto invalid;
        }
        value->string = malloc((size_t)number + 1);
        if (!value->string) {
            fail("MEMORY", "string allocation failed");
            goto invalid;
        }
        if (decode_bytes(in, value->string, (size_t)number)) goto invalid;
        value->string[number] = '\0';
    }
    if (value->kind == SRVX_ARRAY || value->kind == SRVX_MAP) {
        size_t stride = value->kind == SRVX_MAP ? 2 : 1;
        if (number > MAX_ITEMS || number > in->remaining / stride) {
            fail("LIMIT", "array or map exceeds response size limit");
            goto invalid;
        }
        value->count = (size_t)number;
        if (value->count) {
            value->items = calloc(value->count * stride, sizeof *value->items);
            if (!value->items) {
                fail("MEMORY", "response allocation failed");
                goto invalid;
            }
        }
        for (size_t i = 0; i < value->count * stride; ++i) {
            value->items[i] = decode_value(in, depth + 1);
            if (!value->items[i]) goto invalid;
        }
    }
    return value;

invalid:
    srvx_value_free(value);
    return NULL;
}

int srvx_call(srvx_client *client, const char *method, const srvx_arg *args, size_t count, srvx_value **result) {
    if (result) *result = NULL;
    if (!client || !method || (!args && count)) return fail("INVALID_ARGUMENT", "invalid RPC call");
    lock_enter(&client->lock);
    int status = -1;
    if (client->broken || client->fd < 0) {
        fail("CLOSED", "control connection is closed");
        goto done;
    }
    uint32_t id = ++client->id;
    encoder request = {0};
    status = encode_request(&request, id, method, args, count);
    if (status) {
        free(request.bytes);
        goto done;
    }
    status = write_all(client->fd, request.bytes, request.size);
    free(request.bytes);
    if (status) goto broken;
    decoder response = {client->fd, MAX_CONTROL};
    srvx_value *obj = decode_value(&response, 0);
    if (!obj) {
        status = -1;
        goto broken;
    }
    const srvx_value *marker = srvx_value_at(obj, 0);
    const srvx_value *reply_id = srvx_value_at(obj, 1);
    if (srvx_value_count(obj) != 4 || srvx_value_kind(marker) != SRVX_UINT ||
        srvx_value_uint(marker) != 1 || srvx_value_kind(reply_id) != SRVX_UINT ||
        srvx_value_uint(reply_id) != id) {
        srvx_value_free(obj);
        status = fail("PROTOCOL", "invalid RPC response");
        goto broken;
    }
    const srvx_value *error = srvx_value_at(obj, 2);
    if (srvx_value_kind(error) != SRVX_NIL) {
        const char *code = srvx_value_string(srvx_value_get(error, "code"));
        const char *message = srvx_value_string(srvx_value_get(error, "message"));
        status = fail(code ? code : "PROTOCOL", message ? message : "RPC failed");
    } else if (result) {
        *result = obj->items[3];
        obj->items[3] = NULL;
    }
    srvx_value_free(obj);
    goto done;

broken:
    /* Keep caller-owned descriptors open when initial negotiation fails. */
    client->broken = 1;
#ifndef _WIN32
    shutdown(client->fd, SHUT_RDWR);
#endif

done:
    lock_leave(&client->lock);
    return status;
}

int srvx_client_from_fd(int fd, const char *app, srvx_client **out) {
    if (out) *out = NULL;
    if (fd < 0 || !app || !out) return fail("INVALID_ARGUMENT", "invalid client arguments");
    if (configure_socket(fd)) return -1;
    srvx_client *client = calloc(1, sizeof *client);
    if (!client) return fail("MEMORY", "client allocation failed");
    client->app = copy_string(app);
    if (!client->app || lock_init(&client->lock)) {
        free(client->app);
        free(client);
        return fail("MEMORY", "client initialization failed");
    }
    client->fd = fd;
    srvx_arg args[] = {
        {"app", SRVX_STRING, app, 0},
        {"version", SRVX_UINT, NULL, SRVX_ABI_VERSION}
    };
    srvx_value *reply = NULL;
    int status = srvx_call(client, "hello", args, 2, &reply);
    if (!status && srvx_value_uint(srvx_value_get(reply, "version")) != SRVX_ABI_VERSION) {
        status = fail("VERSION_UNSUPPORTED", "daemon response has an unsupported version");
    }
    srvx_value_free(reply);
    if (status) {
        client->fd = -1;
        srvx_client_close(client);
        return -1;
    }
    *out = client;
    return 0;
}

int srvx_client_open(const char *endpoint, const char *app, srvx_client **out) {
    if (out) *out = NULL;
#ifdef _WIN32
    char automatic[256];
    if (!app || !out) return fail("INVALID_ARGUMENT", "invalid client arguments");
    if (!endpoint) {
        if (default_pipe(automatic, sizeof automatic)) return -1;
        endpoint = automatic;
    }
    int fd = connect_pipe(endpoint);
    if (fd < 0) return -1;
#else
    struct sockaddr_un addr = {0};
    if (!endpoint || !app || !out || !*endpoint || strlen(endpoint) >= sizeof addr.sun_path) {
        return fail("INVALID_ARGUMENT", "invalid Unix socket endpoint");
    }
    addr.sun_family = AF_UNIX;
    memcpy(addr.sun_path, endpoint, strlen(endpoint) + 1);
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) return fail("IO", strerror(errno));
    if (connect(fd, (const struct sockaddr *)&addr, sizeof addr)) {
        int status = fail("IO", strerror(errno));
        close_fd(fd);
        return status;
    }
#endif
    if (srvx_client_from_fd(fd, app, out)) {
        close_fd(fd);
        return -1;
    }
    (*out)->endpoint = copy_string(endpoint);
    if (!(*out)->endpoint) {
        srvx_client_close(*out);
        *out = NULL;
        return fail("MEMORY", "endpoint allocation failed");
    }
    return 0;
}

void srvx_client_close(srvx_client *client) {
    if (!client) return;
    if (client->fd >= 0) close_fd(client->fd);
    lock_destroy(&client->lock);
    free(client->endpoint);
    free(client->app);
    free(client);
}

int srvx_service_register(srvx_client *client, const char *type, const char *instance, uint32_t requested, uint32_t *number) {
    if (!number) return fail("INVALID_ARGUMENT", "number output is required");
    srvx_arg args[] = {
        {"type", SRVX_STRING, type, 0},
        {"instance", SRVX_STRING, instance, 0},
        {"number", SRVX_UINT, NULL, requested}
    };
    srvx_value *reply = NULL;
    int status = srvx_call(client, "service.register", args, 3, &reply);
    if (!status) {
        uint64_t value = srvx_value_uint(srvx_value_get(reply, "number"));
        if (!value || value > UINT32_MAX) status = fail("PROTOCOL", "invalid returned service number");
        else *number = (uint32_t)value;
    }
    srvx_value_free(reply);
    return status;
}

static int change_service(srvx_client *client, const char *method, const char *type, const char *instance) {
    srvx_arg args[] = {{"type", SRVX_STRING, type, 0}, {"instance", SRVX_STRING, instance, 0}};
    return srvx_call(client, method, args, 2, NULL);
}

int srvx_service_unregister(srvx_client *client, const char *type, const char *instance) {
    return change_service(client, "service.unregister", type, instance);
}

int srvx_service_release(srvx_client *client, const char *type, const char *instance) {
    return change_service(client, "service.release", type, instance);
}

int srvx_service_allow(srvx_client *client, const char *type, uint32_t number, const char *device, int allowed) {
    srvx_arg args[] = {
        {"type", SRVX_STRING, type, 0},
        {"number", SRVX_UINT, NULL, number},
        {"device", SRVX_STRING, device, 0},
        {"allowed", SRVX_BOOL, NULL, allowed != 0}
    };
    return srvx_call(client, "service.allow", args, 4, NULL);
}

/* Private to one attached stream. Only a ready bit and payload live here. */
#define SLOT_OFFSET 64u
#define SLOT_SIZE (SLOT_OFFSET + SRVX_MAX_BULK)
static unsigned char *open_slot(const char *id) {
    if (!id || strlen(id) != 24 || strspn(id, "0123456789abcdef") != 24) return NULL;
#ifdef _WIN32
    char name[40];
    snprintf(name, sizeof name, "Local\\srvx-%s", id);
    DWORD access = FILE_MAP_READ | FILE_MAP_WRITE;
    HANDLE mapping = OpenFileMappingA(access, FALSE, name);
    if (!mapping) return NULL;
    void *view = MapViewOfFile(mapping, access, 0, 0, SLOT_SIZE);
    CloseHandle(mapping);
    return view;
#elif defined(__APPLE__)
    char name[32];
    snprintf(name, sizeof name, "/srvx-%s", id);
    int fd = shm_open(name, O_RDWR, 0);
    if (fd < 0) return NULL;
    void *view = mmap(NULL, SLOT_SIZE, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    close(fd);
    if (view == MAP_FAILED) return NULL;
    shm_unlink(name);
    return view;
#else
    return NULL;
#endif
}

#ifdef __linux__
/* The ring descriptor follows the attach response on its own tagged byte.
   Always dispose of extra descriptors, including on truncated messages. */
static int receive_ring(int socket_fd, unsigned char **slot) {
    unsigned char tag = 0;
    struct iovec vec = {&tag, 1};
    union { struct cmsghdr align; unsigned char bytes[CMSG_SPACE(sizeof(int))]; } aux;
    struct msghdr msg = {0};
    msg.msg_iov = &vec;
    msg.msg_iovlen = 1;
    msg.msg_control = aux.bytes;
    msg.msg_controllen = sizeof aux.bytes;
    ssize_t n;
    do { n = recvmsg(socket_fd, &msg, MSG_CMSG_CLOEXEC); } while (n < 0 && errno == EINTR);
    if (n != 1) return fail("IO", "missing ring descriptor");
    int fd = -1, invalid = tag != 2 || (msg.msg_flags & MSG_CTRUNC);
    for (struct cmsghdr *h = CMSG_FIRSTHDR(&msg); h; h = CMSG_NXTHDR(&msg, h)) {
        if (h->cmsg_level != SOL_SOCKET || h->cmsg_type != SCM_RIGHTS) {
            invalid = 1;
            continue;
        }
        size_t count = (h->cmsg_len - CMSG_LEN(0)) / sizeof(int);
        for (size_t i = 0; i < count; ++i) {
            int got;
            memcpy(&got, CMSG_DATA(h) + sizeof(int)*i, sizeof got);
            if (fd < 0) fd = got;
            else { close(got); invalid = 1; }
        }
    }
    int required = F_SEAL_GROW | F_SEAL_SHRINK | F_SEAL_SEAL;
    int seals = fd < 0 ? -1 : fcntl(fd, F_GET_SEALS);
    struct stat st;
    if (invalid || seals < 0 || (seals & required) != required || fstat(fd, &st)
        || !S_ISREG(st.st_mode) || st.st_nlink || st.st_size != SLOT_SIZE) {
        if (fd >= 0) close(fd);
        return fail("PROTOCOL", "invalid ring descriptor");
    }
    void *view = mmap(NULL, SLOT_SIZE, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    close(fd);
    if (view != MAP_FAILED) *slot = view;
    return 0;
}
#endif

static int attach_mapping(int fd, const char *id, unsigned char **out) {
#ifdef __linux__
    if (id && !strcmp(id, "fd")) return receive_ring(fd, out);
#else
    (void)fd;
#endif
    *out = open_slot(id);
    return 0;
}

static int channel_call(srvx_client *client, const char *method, const srvx_arg *args, size_t count, srvx_channel **out) {
    if (out) *out = NULL;
    if (!client || !client->endpoint || !out) return fail("INVALID_ARGUMENT", "a local endpoint and channel output are required");
    srvx_value *reply = NULL;
    srvx_client *attachment = NULL;
    srvx_channel *channel = NULL;
    int status = -1;
    if (srvx_call(client, method, args, count, &reply)) goto done;
    const char *token = srvx_value_string(srvx_value_get(reply, "token"));
    const char *peer = srvx_value_string(srvx_value_get(reply, "peer"));
    const char *mode = srvx_value_string(srvx_value_get(reply, "mode"));
    if (!token || !peer || !mode) {
        fail("PROTOCOL", "invalid session descriptor");
        goto done;
    }
    channel = calloc(1, sizeof *channel);
    if (!channel) {
        fail("MEMORY", "channel allocation failed");
        goto done;
    }
    channel->fd = -1;
    channel->peer = copy_string(peer);
    channel->mode = copy_string(mode);
    const char *transport = srvx_value_string(srvx_value_get(reply, "transport"));
    channel->transport = copy_string(transport ? transport : "unknown");
    if (!channel->peer || !channel->mode || !channel->transport) {
        fail("MEMORY", "session description allocation failed");
        goto done;
    }
    if (srvx_client_open(client->endpoint, client->app, &attachment)) goto done;
    srvx_arg attach[] = {{"token", SRVX_STRING, token, 0}, {"bulk", SRVX_BOOL, NULL, 1},
                         {"slot_v1", SRVX_BOOL, NULL, 1}, {"ring_v1", SRVX_BOOL, NULL, 1},
                         {"rx_v1", SRVX_BOOL, NULL, 1}};
    srvx_value *options = NULL;
    int stream = strcmp(mode, "stream") == 0;
    if (srvx_call(attachment, "data.attach", attach, stream ? 5 : 1, &options)) goto done;
    channel->send_limit = srvx_value_uint(srvx_value_get(options, "max_bulk")) == SRVX_MAX_BULK
        ? SRVX_MAX_BULK : SRVX_MAX_DATA;
    if (stream && channel->send_limit == SRVX_MAX_BULK) {
        const char *id = srvx_value_string(srvx_value_get(options, "ring_v1"));
        const char *tx = id ? id : srvx_value_string(srvx_value_get(options, "slot_v1"));
        const char *rx = srvx_value_string(srvx_value_get(options, "rx_v1"));
        if ((tx && attach_mapping(attachment->fd, tx, &channel->slot)) ||
            (rx && attach_mapping(attachment->fd, rx, &channel->rx))) {
            srvx_value_free(options);
            goto done;
        }
        channel->ring = id && channel->slot;
        if (rx) {
            unsigned char ack = channel->rx != NULL;
            if (write_all(attachment->fd, &ack, 1)) {
                srvx_value_free(options);
                goto done;
            }
        }
    }
    srvx_value_free(options);
    channel->fd = attachment->fd;
    attachment->fd = -1;
    *out = channel;
    channel = NULL;
    status = 0;

done:
    srvx_channel_close(channel);
    srvx_client_close(attachment);
    srvx_value_free(reply);
    return status;
}

int srvx_channel_open(srvx_client *client, const char *device, const char *type, uint32_t number, const char *mode, srvx_channel **out) {
    srvx_arg args[] = {
        {"device", SRVX_STRING, device, 0}, {"type", SRVX_STRING, type, 0},
        {"number", SRVX_UINT, NULL, number}, {"mode", SRVX_STRING, mode, 0}
    };
    return channel_call(client, "service.open", args, 4, out);
}

int srvx_channel_accept(srvx_client *client, const char *type, uint32_t number, uint32_t timeout_ms, srvx_channel **out) {
    srvx_arg args[] = {
        {"type", SRVX_STRING, type, 0}, {"number", SRVX_UINT, NULL, number},
        {"timeout_ms", SRVX_UINT, NULL, timeout_ms}
    };
    return channel_call(client, "service.accept", args, 3, out);
}

const char *srvx_channel_peer(const srvx_channel *channel) { return channel ? channel->peer : NULL; }
const char *srvx_channel_mode(const srvx_channel *channel) { return channel ? channel->mode : NULL; }

const char *srvx_channel_transport(const srvx_channel *channel) { return channel ? channel->transport : NULL; }

static int write_block(srvx_channel *channel, const void *data, size_t size) {
    unsigned char header[4] = {(unsigned char)(size >> 24), (unsigned char)(size >> 16),
                               (unsigned char)(size >> 8), (unsigned char)size};
    if (write_all(channel->fd, header, sizeof header)) return -1;
    return write_all(channel->fd, data, size);
}

int srvx_channel_write(srvx_channel *channel, const void *data, size_t size) {
    if (!channel || (!data && size) || size > SRVX_MAX_DATA) return fail("INVALID_ARGUMENT", "invalid data frame");
    return write_block(channel, data, size);
}

int srvx_stream_write_all(srvx_channel *channel, const void *data, size_t size) {
    if (!channel || strcmp(channel->mode, "stream") || (!data && size))
        return fail("INVALID_ARGUMENT", "expected stream and input buffer");
    const unsigned char *p = data;
    while (size) {
        size_t n = size < channel->send_limit ? size : channel->send_limit;
        if (write_block(channel, p, n)) return -1;
        p += n;
        size -= n;
    }
    return 0;
}

int srvx_stream_supports_shared(const srvx_channel *channel) {
    return channel && channel->slot != NULL;
}

int srvx_stream_supports_ring(const srvx_channel *channel) {
    return channel && channel->ring;
}

static uint32_t load_counter(unsigned char *address) {
#ifdef _WIN32
    return (uint32_t)InterlockedCompareExchange((volatile LONG *)address, 0, 0);
#else
    return __atomic_load_n((uint32_t *)address, __ATOMIC_ACQUIRE);
#endif
}

static unsigned char *reserve_chunk(srvx_channel *ch, size_t *n) {
    if (!ch->slot) return NULL;
    if (!ch->ring) return load_counter(ch->slot) ? NULL : ch->slot + SLOT_OFFSET;
    uint32_t used = ch->cursor - load_counter(ch->slot + 32);
    if (used >= SRVX_MAX_BULK) return NULL;
    size_t start = ch->cursor % SRVX_MAX_BULK;
    if (*n > SRVX_MAX_BULK - used) *n = SRVX_MAX_BULK - used;
    if (*n > SRVX_MAX_BULK - start) *n = SRVX_MAX_BULK - start;
    return ch->slot + SLOT_OFFSET + start;
}

static int publish_chunk(srvx_channel *ch, size_t n) {
    ch->cursor = ch->ring ? ch->cursor + (uint32_t)n : 1;
#ifdef _WIN32
    InterlockedExchange((volatile LONG *)ch->slot, (LONG)ch->cursor);
#else
    __atomic_store_n((uint32_t *)ch->slot, ch->cursor, __ATOMIC_RELEASE);
#endif
    unsigned char header[8] = {255, 255, 255, 254,
        (unsigned char)(n >> 24), (unsigned char)(n >> 16), (unsigned char)(n >> 8), (unsigned char)n};
    if (ch->ring) {
        header[4] |= 0x80;
        return write_all(ch->fd, header + 4, 4);
    }
    return write_all(ch->fd, header, sizeof header);
}

static int send_chunks(srvx_channel *ch, const unsigned char *p, uint64_t size,
                       srvx_fill_fn fill, void *context) {
    size_t limit = ch->ring ? 2 * SRVX_MAX_DATA : ch->send_limit;
    unsigned char *scratch = NULL;
    int status = 0;
    while (size) {
        size_t n = size < limit ? (size_t)size : limit;
        unsigned char *dst = reserve_chunk(ch, &n);
        if (fill) {
            if (!dst && !scratch) {
                scratch = malloc(limit);
                if (!scratch) return fail("MEMORY", "stream allocation failed");
            }
            if (fill(context, dst ? dst : scratch, n)) {
                status = fail("IO", "stream producer failed");
                break;
            }
        } else if (dst) {
            memcpy(dst, p, n);
        }
        status = dst ? publish_chunk(ch, n) : write_block(ch, fill ? scratch : p, n);
        if (status) break;
        if (!fill) p += n;
        size -= n;
    }
    free(scratch);
    return status;
}

int srvx_stream_write_shared(srvx_channel *channel, const void *data, size_t size) {
    if (!channel || strcmp(channel->mode, "stream") || (!data && size))
        return fail("INVALID_ARGUMENT", "invalid shared input");
    return send_chunks(channel, data, size, NULL, NULL);
}

int srvx_stream_send_from(srvx_channel *channel, uint64_t size, srvx_fill_fn fill, void *context) {
    if (!channel || strcmp(channel->mode, "stream") || !fill)
        return fail("INVALID_ARGUMENT", "expected stream and fill callback");
    return send_chunks(channel, NULL, size, fill, context);
}

int srvx_stream_supports_receive_ring(const srvx_channel *ch) {
    return ch && ch->rx != NULL;
}

static void release_rx(srvx_channel *ch, size_t size) {
    ch->rx_cursor += (uint32_t)size;
#ifdef _WIN32
    InterlockedExchange((volatile LONG *)(ch->rx + 32), (LONG)ch->rx_cursor);
#else
    __atomic_store_n((uint32_t *)(ch->rx + 32), ch->rx_cursor, __ATOMIC_RELEASE);
#endif
}

static uint32_t decode_size(const unsigned char *p) {
    return (uint32_t)p[0] << 24 | (uint32_t)p[1] << 16 | (uint32_t)p[2] << 8 | p[3];
}

static int read_size(srvx_channel *ch, size_t *size) {
    unsigned char header[4];
    if (!ch->batch) {
        if (read_all(ch->fd, header, sizeof header)) return -1;
        uint32_t count = decode_size(header);
        if (!ch->rx || count != 0x80000000u) {
            if (count > SRVX_MAX_DATA) return fail("LIMIT", "data frame exceeds size limit");
            ch->rx_frame = 0;
            *size = count;
            return 0;
        }
#ifdef _WIN32
        ch->batch = (uint32_t)InterlockedExchange((volatile LONG *)(ch->rx + 8), 0);
#else
        ch->batch = __atomic_exchange_n((uint32_t *)(ch->rx + 8), 0, __ATOMIC_ACQ_REL);
#endif
    }
    uint32_t available = load_counter(ch->rx) - ch->rx_cursor;
    if (ch->batch < 4 || ch->batch > available || available > SRVX_MAX_BULK)
        return fail("PROTOCOL", "invalid receive batch");
    for (unsigned i = 0; i < 4; ++i)
        header[i] = ch->rx[SLOT_OFFSET + (ch->rx_cursor + i) % SRVX_MAX_BULK];
    uint32_t count = decode_size(header);
    if (count > SRVX_MAX_DATA || count > ch->batch - 4)
        return fail("PROTOCOL", "invalid receive frame");
    ch->batch -= count + 4;
    ch->rx_frame = 1;
    release_rx(ch, 4);
    *size = count;
    return 0;
}

static int consume_bytes(srvx_channel *ch, unsigned char *dst, uint64_t size,
                         srvx_consume_fn consume, void *context) {
    unsigned char *scratch = NULL;
    int status = -1;
    while (size) {
        while (!ch->remaining) {
            if (read_size(ch, &ch->remaining)) goto done;
        }
        size_t n = size < ch->remaining ? (size_t)size : ch->remaining;
        const unsigned char *data;
        if (ch->rx_frame) {
            size_t start = ch->rx_cursor % SRVX_MAX_BULK;
            if (n > SRVX_MAX_BULK - start) n = SRVX_MAX_BULK - start;
            data = ch->rx + SLOT_OFFSET + start;
            if (dst) memcpy(dst, data, n);
        } else {
            if (consume && !scratch) {
                scratch = malloc(SRVX_MAX_DATA);
                if (!scratch) return fail("MEMORY", "receive allocation failed");
            }
            if (read_all(ch->fd, dst ? dst : scratch, n)) goto done;
            data = dst ? dst : scratch;
        }
        if (consume && consume(context, data, n)) {
            fail("IO", "stream consumer failed");
            goto done;
        }
        if (ch->rx_frame) release_rx(ch, n);
        if (dst) dst += n;
        ch->remaining -= n;
        size -= n;
    }
    status = 0;
done:
    free(scratch);
    return status;
}

int srvx_stream_read_exact(srvx_channel *channel, void *data, size_t size) {
    if (!channel || strcmp(channel->mode, "stream") || (!data && size))
        return fail("INVALID_ARGUMENT", "expected stream and output buffer");
    return consume_bytes(channel, data, size, NULL, NULL);
}

int srvx_stream_receive_to(srvx_channel *channel, uint64_t size, srvx_consume_fn consume, void *context) {
    if (!channel || strcmp(channel->mode, "stream") || !consume)
        return fail("INVALID_ARGUMENT", "expected stream and consumer");
    return consume_bytes(channel, NULL, size, consume, context);
}

int srvx_channel_read(srvx_channel *channel, void **data, size_t *size) {
    if (!channel || !data || !size) return fail("INVALID_ARGUMENT", "invalid data outputs");
    *data = NULL;
    *size = 0;
    if (channel->remaining) return fail("INVALID_ARGUMENT", "finish reading the current stream frame first");
    size_t count;
    if (read_size(channel, &count)) return -1;
    void *buffer = malloc(count ? count : 1);
    if (!buffer) return fail("MEMORY", "data frame allocation failed");
    channel->remaining = count;
    if (consume_bytes(channel, buffer, count, NULL, NULL)) {
        free(buffer);
        return -1;
    }
    *data = buffer;
    *size = count;
    return 0;
}

void srvx_channel_close(srvx_channel *channel) {
    if (!channel) return;
    if (channel->fd >= 0) close_fd(channel->fd);
#ifdef _WIN32
    if (channel->rx) UnmapViewOfFile(channel->rx);
    if (channel->slot) UnmapViewOfFile(channel->slot);
#elif defined(__APPLE__) || defined(__linux__)
    if (channel->rx) munmap(channel->rx, SLOT_SIZE);
    if (channel->slot) munmap(channel->slot, SLOT_SIZE);
#endif
    free(channel->peer);
    free(channel->mode);
    free(channel->transport);
    free(channel);
}
