#include "srvx.h"
#include <stdint.h>
#include <stdio.h>
#include <string.h>

#define CHECK(expr) do { if (!(expr)) { \
    fprintf(stderr, "line %d: %s failed\n", __LINE__, #expr); \
    return 1; \
} } while (0)

/* fd 3 is the Unix stream inherited from the Go test process. */
int main(int argc, char **argv) {
    srvx_client *client = NULL;
    uint32_t a = 0, b = 0;
    CHECK(argc == 2);
    CHECK(srvx_client_from_fd(3, "interop", &client) == 0);
    if (!strcmp(argv[1], "register")) {
        CHECK(srvx_service_register(client, "echo", "alpha", 1, &a) == 0);
        CHECK(a == 1);
        CHECK(srvx_service_register(client, "echo", "beta", 1, &b) != 0);
        CHECK(srvx_service_register(client, "echo", "beta", 0, &b) == 0);
        CHECK(b != 0 && b != a);
        printf("%u\n", (unsigned)b);
    } else if (!strcmp(argv[1], "restore")) {
        CHECK(srvx_service_register(client, "echo", "beta", 0, &b) == 0);
        CHECK(srvx_service_register(client, "echo", "alpha", 0, &a) == 0);
        CHECK(a == 1 && b != 0 && b != a);
        printf("%u\n", (unsigned)b);
    } else if (!strcmp(argv[1], "release")) {
        CHECK(srvx_service_release(client, "echo", "alpha") == 0);
        CHECK(srvx_service_register(client, "echo", "gamma", 1, &a) == 0);
        CHECK(a == 1);
    } else {
        return 2;
    }
    srvx_client_close(client);
    return 0;
}
