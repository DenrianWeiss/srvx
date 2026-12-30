#include "srvx.h"
#include <stdio.h>

#define CHECK(x) do { if (!(x)) { fprintf(stderr, "%d: %s: %s\n", __LINE__, #x, srvx_error_message()); return 1; } } while (0)
static int fill(void *ctx, void *dst, size_t n) {
    size_t *offset = ctx;
    for (size_t i = 0; i < n; ++i) ((unsigned char *)dst)[i] = (unsigned char)(*offset + i);
    *offset += n;
    return 0;
}

static int consume(void *ctx, const void *src, size_t n) {
    size_t *offset = ctx;
    for (size_t i = 0; i < n; ++i)
        if (((const unsigned char *)src)[i] != (unsigned char)(*offset + i)) return -1;
    *offset += n;
    return 0;
}

int main(int argc, char **argv) {
    srvx_client *c = NULL;
    srvx_channel *ch = NULL;
    uint32_t number = 0;
    CHECK(argc == 2);
    CHECK(!srvx_client_open(argv[1], "slot-test", &c));
    CHECK(!srvx_service_register(c, "echo", "shared", 1, &number));
    CHECK(!srvx_channel_accept(c, "echo", number, 5000, &ch));
    CHECK(srvx_stream_supports_shared(ch) && srvx_stream_supports_ring(ch));
    static unsigned char data[SRVX_MAX_BULK + 17];
    for (size_t i = 0; i < sizeof data; ++i) data[i] = (unsigned char)i;
    CHECK(!srvx_stream_write_shared(ch, data, sizeof data));
    size_t offset = 0;
    CHECK(!srvx_stream_send_from(ch, sizeof data, fill, &offset));
    CHECK(offset == sizeof data);
    CHECK(srvx_stream_supports_receive_ring(ch));
    for (int i = 0; i < 3; ++i) {
        offset = 0;
        CHECK(!srvx_stream_receive_to(ch, sizeof data, consume, &offset));
        CHECK(offset == sizeof data);
    }
    unsigned char ack;
    CHECK(!srvx_stream_read_exact(ch, &ack, 1) && ack == 1);
    srvx_channel_close(ch);
    srvx_client_close(c);
    return 0;
}
