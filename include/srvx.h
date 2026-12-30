#ifndef SRVX_H
#define SRVX_H

#include <stddef.h>
#include <stdint.h>

#if defined(_WIN32)
#if defined(SRVX_BUILD_DLL)
#define SRVX_API __declspec(dllexport)
#elif defined(SRVX_USE_DLL)
#define SRVX_API __declspec(dllimport)
#else
#define SRVX_API
#endif
#elif defined(__GNUC__) || defined(__clang__)
#define SRVX_API __attribute__((visibility("default")))
#else
#define SRVX_API
#endif

#ifdef __cplusplus
extern "C" {
#endif

#define SRVX_ABI_VERSION 1
#define SRVX_MAX_BULK (1024u * 1024u)
#define SRVX_MAX_DATA (64u * 1024u)

typedef struct srvx_client srvx_client;
typedef struct srvx_value srvx_value;
typedef struct srvx_channel srvx_channel;

typedef enum {
    SRVX_NIL,
    SRVX_UINT,
    SRVX_BOOL,
    SRVX_STRING,
    SRVX_ARRAY,
    SRVX_MAP
} srvx_kind;

typedef struct {
    const char *key;
    srvx_kind kind;
    const char *string;
    uint64_t number;
} srvx_arg;

/* Calls return 0 on success and -1 on failure. Errors are thread-local. */
SRVX_API const char *srvx_error_code(void);
SRVX_API const char *srvx_error_message(void);

/* Windows: UTF-8 local pipe path, or NULL for the current user's default pipe. */
SRVX_API int srvx_client_open(const char *endpoint, const char *app, srvx_client **out);
/* The client takes ownership of fd if this call succeeds.
   Windows: pass a CRT descriptor for a duplex pipe, not a raw HANDLE. */
SRVX_API int srvx_client_from_fd(int fd, const char *app, srvx_client **out);
#ifdef _WIN32
/* Local named pipe server PID, or 0 when unavailable. */
SRVX_API uint32_t srvx_client_server_pid(const srvx_client *client);
#endif
SRVX_API void srvx_client_close(srvx_client *client);

/* Pass NULL for args with count 0, or for result to discard the response. */
SRVX_API int srvx_call(srvx_client *client, const char *method, const srvx_arg *args, size_t count, srvx_value **result);
SRVX_API void srvx_value_free(srvx_value *value);
SRVX_API srvx_kind srvx_value_kind(const srvx_value *value);
SRVX_API const char *srvx_value_string(const srvx_value *value);
SRVX_API uint64_t srvx_value_uint(const srvx_value *value);
SRVX_API int srvx_value_bool(const srvx_value *value);
SRVX_API size_t srvx_value_count(const srvx_value *value);
SRVX_API const srvx_value *srvx_value_at(const srvx_value *value, size_t index);
SRVX_API const srvx_value *srvx_value_get(const srvx_value *value, const char *key);

SRVX_API int srvx_service_register(srvx_client *client, const char *type, const char *instance, uint32_t requested, uint32_t *number);
SRVX_API int srvx_service_unregister(srvx_client *client, const char *type, const char *instance);
SRVX_API int srvx_service_release(srvx_client *client, const char *type, const char *instance);
SRVX_API int srvx_service_allow(srvx_client *client, const char *type, uint32_t number, const char *device, int allowed);

/* Open and accept require a client created with srvx_client_open. */
SRVX_API int srvx_channel_open(srvx_client *client, const char *device, const char *type, uint32_t number, const char *mode, srvx_channel **out);
SRVX_API int srvx_channel_accept(srvx_client *client, const char *type, uint32_t number, uint32_t timeout_ms, srvx_channel **out);
SRVX_API const char *srvx_channel_peer(const srvx_channel *channel);
SRVX_API const char *srvx_channel_mode(const srvx_channel *channel);
/* Borrowed until the channel closes. "unknown" for older daemons. */
SRVX_API const char *srvx_channel_transport(const srvx_channel *channel);
SRVX_API int srvx_channel_write(srvx_channel *channel, const void *data, size_t size);
/* A success may contain an empty frame. Free the returned data with srvx_free. */
SRVX_API int srvx_channel_read(srvx_channel *channel, void **data, size_t *size);
/* Stream only. No length prefix. Zero bytes is a no-op. Serialize each
   direction and close on I/O failure. Finish partial frames with read_exact
   before switching back to channel_read. Buffers remain caller-owned. */
SRVX_API int srvx_stream_write_all(srvx_channel *channel, const void *data, size_t size);
/* Returns 1 when a shared sending slot is available, 0 otherwise.
   write_shared falls back to write_all for unsupported or busy slots. */
SRVX_API int srvx_stream_supports_shared(const srvx_channel *channel);
SRVX_API int srvx_stream_supports_ring(const srvx_channel *channel);
/* Fill precisely size bytes and return 0, or return nonzero to abort.
   Never retain dst, close the channel or re-enter the writer in fill. */
typedef int (*srvx_fill_fn)(void *context, void *dst, size_t size);
SRVX_API int srvx_stream_send_from(srvx_channel *channel, uint64_t size, srvx_fill_fn fill, void *context);
SRVX_API int srvx_stream_write_shared(srvx_channel *channel, const void *data, size_t size);
/* The read-only span is valid only until consume returns. Return zero on
   success. Do not close or re-enter the reader in the callback. */
typedef int (*srvx_consume_fn)(void *context, const void *src, size_t size);
SRVX_API int srvx_stream_supports_receive_ring(const srvx_channel *channel);
SRVX_API int srvx_stream_receive_to(srvx_channel *channel, uint64_t size, srvx_consume_fn consume, void *context);
SRVX_API int srvx_stream_read_exact(srvx_channel *channel, void *data, size_t size);
SRVX_API void srvx_channel_close(srvx_channel *channel);
SRVX_API void srvx_free(void *data);

#ifdef __cplusplus
}
#endif
#endif
