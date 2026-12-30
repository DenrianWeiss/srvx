#include "srvx.h"
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <unistd.h>

/* Test-only transport injection compiled with -Dconnect=use_test_socket.
 * The parent supplies a control connection and a data connection. */
int use_test_socket(int fd, const struct sockaddr *addr, socklen_t len) {
    (void)addr;
    (void)len;
    static int next = 3;
    if (next > 4 || dup2(next, fd) < 0) return -1;
    close(next++);
    return 0;
}

#define CHECK(expr) do { if (!(expr)) { \
    fprintf(stderr, "line %d: %s failed (%s)\n", __LINE__, #expr, srvx_error_message()); \
    return 1; \
} } while (0)

int main(int argc, char **argv) {
    CHECK(argc == 3);
    srvx_client *client = NULL;
    srvx_channel *channel = NULL;
    CHECK(srvx_client_open("test", "interop", &client) == 0);
    int stream = argv[2][0] == 'C';
    const char *mode = stream ? "stream" : "datagram";
    CHECK(srvx_channel_open(client, argv[1], "echo", 1, mode, &channel) == 0);
    CHECK(strcmp(srvx_channel_peer(channel), argv[1]) == 0);
    CHECK(strcmp(srvx_channel_mode(channel), mode) == 0);
    unsigned char payload[] = {(unsigned char)argv[2][0], 0, 255};
    CHECK(srvx_channel_write(channel, payload, sizeof payload) == 0);
    void *data = NULL;
    size_t size = 0;
    CHECK(srvx_channel_read(channel, &data, &size) == 0);
    CHECK(size == sizeof payload && memcmp(data, payload, size) == 0);
    srvx_free(data);
    static unsigned char block[SRVX_MAX_BULK + 37];
    CHECK(srvx_channel_write(channel, block, sizeof block) == -1);
    if (stream) {
        for (size_t i = 0; i < sizeof block; ++i) block[i] = (unsigned char)i;
        CHECK(srvx_stream_write_shared(channel, block, sizeof block) == 0);
        memset(block, 0, sizeof block);
        CHECK(srvx_stream_read_exact(channel, block, 7) == 0);
        CHECK(srvx_channel_read(channel, &data, &size) == -1);
        CHECK(srvx_stream_read_exact(channel, block + 7, sizeof block - 7) == 0);
        for (size_t i = 0; i < sizeof block; ++i) CHECK(block[i] == (unsigned char)i);
    } else {
        CHECK(srvx_stream_write_all(channel, block, 1) == -1);
        CHECK(srvx_stream_read_exact(channel, block, 1) == -1);
    }
    srvx_channel_close(channel);
    srvx_client_close(client);
    return 0;
}
