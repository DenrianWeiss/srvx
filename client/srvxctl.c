#if !defined(_POSIX_C_SOURCE)
#define _POSIX_C_SOURCE 200809L
#endif
#include "srvx.h"

#include <errno.h>
#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <process.h>
#include <io.h>
#include <fcntl.h>
#else
#include <pthread.h>
#endif
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static const char app[] = "srvxctl";

static void usage(void) {
    fputs(
        "Usage: srvxctl [--endpoint PATH] COMMAND [ARGS]\n"
        "  init | invite | devices | discover\n"
        "  join INVITATION [ADDRESS]\n"
        "  remove DEVICE | services DEVICE\n"
        "  echo TYPE INSTANCE [NUMBER]\n"
        "  send DEVICE TYPE NUMBER stream|datagram MESSAGE...\n"
        "  release TYPE INSTANCE\n"
        "Set SRVX_TRACE=1 to print the negotiated transport for send to stderr.\n", stderr);
}

static const char *text(const srvx_value *v, const char *key) {
    const char *str = srvx_value_string(srvx_value_get(v, key));
    return str ? str : "";
}

static int call_plain(srvx_client *client, const char *method) {
    srvx_value *reply = NULL;
    if (srvx_call(client, method, NULL, 0, &reply)) return -1;
    if (!strcmp(method, "network.create")) {
        printf("%s\t%s\n", text(reply, "network"), text(reply, "id"));
    } else if (!strcmp(method, "network.invite")) {
        const char *invitation = srvx_value_string(reply);
        if (invitation) puts(invitation);
    } else {
        for (size_t i = 0; i < srvx_value_count(reply); ++i) {
            const srvx_value *item = srvx_value_at(reply, i);
            const char *address = srvx_value_string(item);
            if (address) puts(address);
            else printf("%s\t%s\t%s\t%s\n", text(item, "id"), text(item, "name"), text(item, "address"),
                        srvx_value_bool(srvx_value_get(item, "self")) ? "self" :
                        srvx_value_bool(srvx_value_get(item, "online")) ? "online" : "offline");
        }
    }
    srvx_value_free(reply);
    return 0;
}

static int call_device(srvx_client *client, const char *method, const char *id) {
    srvx_arg device = {"device", SRVX_STRING, id, 0};
    srvx_value *reply = NULL;
    if (srvx_call(client, method, &device, 1, &reply)) return -1;
    if (!strcmp(method, "service.list")) {
        for (size_t i = 0; i < srvx_value_count(reply); ++i) {
            const srvx_value *item = srvx_value_at(reply, i);
            printf("%s\t%u\n", text(item, "type"), (unsigned)srvx_value_uint(srvx_value_get(item, "number")));
        }
    }
    srvx_value_free(reply);
    return 0;
}

static int number_from(const char *str, uint32_t *out) {
    if (!str || !*str || *str < '0' || *str > '9') return -1;
    char *end = NULL;
    errno = 0;
    unsigned long value = strtoul(str, &end, 10);
    if (errno || *end || value > UINT32_MAX) return -1;
    *out = (uint32_t)value;
    return 0;
}

#ifdef _WIN32
static unsigned __stdcall serve_echo(void *arg) {
#else
static void *serve_echo(void *arg) {
#endif
    srvx_channel *channel = arg;
    for (;;) {
        void *data;
        size_t size;
        if (srvx_channel_read(channel, &data, &size)) break;
        int status = srvx_channel_write(channel, data, size);
        srvx_free(data);
        if (status) break;
    }
    srvx_channel_close(channel);
    return 0;
}

static int run_echo(srvx_client *client, const char *type, const char *instance, uint32_t number) {
    if (srvx_service_register(client, type, instance, number, &number) ||
        srvx_service_allow(client, type, number, "*", 1)) return -1;
    printf("%s\t%u\n", type, (unsigned)number);
    fflush(stdout);
    for (;;) {
        srvx_channel *channel = NULL;
        if (srvx_channel_accept(client, type, number, 5000, &channel)) {
            if (!strcmp(srvx_error_code(), "TIMEOUT")) continue;
            return -1;
        }
#ifdef _WIN32
        uintptr_t worker = _beginthreadex(NULL, 0, serve_echo, channel, 0, NULL);
        if (worker) CloseHandle((HANDLE)worker);
        else {
            fprintf(stderr, "srvxctl: %s\n", strerror(errno));
            srvx_channel_close(channel);
        }
#else
        pthread_t worker;
        int status = pthread_create(&worker, NULL, serve_echo, channel);
        if (status) {
            fprintf(stderr, "srvxctl: %s\n", strerror(status));
            srvx_channel_close(channel);
            continue;
        }
        pthread_detach(worker);
#endif
    }
}

static int run_send(srvx_client *client, const char *device, const char *type, uint32_t number,
                    const char *mode, int count, char **messages) {
    srvx_channel *channel = NULL;
    if (srvx_channel_open(client, device, type, number, mode, &channel)) return -1;
    const char *trace = getenv("SRVX_TRACE");
    if (trace && !strcmp(trace, "1")) {
        fprintf(stderr, "transport=%s\n", srvx_channel_transport(channel));
    }
    int status = 0;
    for (int i = 0; i < count; ++i) {
        void *data;
        size_t size;
        if (srvx_channel_write(channel, messages[i], strlen(messages[i])) ||
            srvx_channel_read(channel, &data, &size)) {
            status = -1;
            break;
        }
        fwrite(data, 1, size, stdout);
        fputc('\n', stdout);
        srvx_free(data);
    }
    srvx_channel_close(channel);
    return status;
}

static int run(int argc, char **argv, const char *endpoint) {
    if (argc < 2) { usage(); return 2; }
    if (!strcmp(argv[1], "--help")) { usage(); return 0; }
    if (endpoint && !*endpoint) endpoint = NULL;
    int start = 1;
    if (!strcmp(argv[start], "--endpoint")) {
        if (argc < 4) { usage(); return 2; }
        endpoint = argv[2];
        start = 3;
    }
#ifndef _WIN32
    char default_endpoint[1024];
    if (!endpoint) {
        const char *base = getenv("XDG_RUNTIME_DIR");
        const char *suffix = "/srvx.sock";
        if (!base || *base != '/') {
            base = getenv("XDG_DATA_HOME");
            suffix = "/srvx/srvx.sock";
            if (!base || *base != '/') {
                base = getenv("HOME");
                suffix = "/.local/share/srvx/srvx.sock";
            }
        }
        int size = base ? snprintf(default_endpoint, sizeof default_endpoint, "%s%s", base, suffix) : -1;
        if (size < 0 || (size_t)size >= sizeof default_endpoint) {
            fputs("srvxctl: specify a local endpoint\n", stderr);
            return 2;
        }
        endpoint = default_endpoint;
    }
#endif
    argc -= start;
    argv += start;
    const char *command = argv[0];
    srvx_client *client = NULL;
    if (srvx_client_open(endpoint, app, &client)) {
        fprintf(stderr, "srvxctl: %s: %s\n", srvx_error_code(), srvx_error_message());
        return 1;
    }

    int status = 2;
    if (argc == 1 && !strcmp(command, "init")) status = call_plain(client, "network.create");
    else if (argc == 1 && !strcmp(command, "invite")) status = call_plain(client, "network.invite");
    else if (argc == 1 && !strcmp(command, "devices")) status = call_plain(client, "device.list");
    else if (argc == 1 && !strcmp(command, "discover")) status = call_plain(client, "device.discover");
    else if ((argc == 2 || argc == 3) && !strcmp(command, "join")) {
        srvx_arg args[] = {{"invite", SRVX_STRING, argv[1], 0}, {"address", SRVX_STRING, argc == 3 ? argv[2] : "", 0}};
        status = srvx_call(client, "network.join", args, 2, NULL);
    } else if (argc == 2 && !strcmp(command, "remove")) status = call_device(client, "device.remove", argv[1]);
    else if (argc == 2 && !strcmp(command, "services")) status = call_device(client, "service.list", argv[1]);
    else if ((argc == 3 || argc == 4) && !strcmp(command, "echo")) {
        uint32_t number = 0;
        if (argc == 3 || !number_from(argv[3], &number)) status = run_echo(client, argv[1], argv[2], number);
    } else if (argc >= 6 && !strcmp(command, "send")) {
        uint32_t number;
        if (!number_from(argv[3], &number) && number) status = run_send(client, argv[1], argv[2], number, argv[4], argc - 5, argv + 5);
    } else if (argc == 3 && !strcmp(command, "release")) status = srvx_service_release(client, argv[1], argv[2]);

    if (status == 2) usage();
    if (status < 0) fprintf(stderr, "srvxctl: %s: %s\n", srvx_error_code(), srvx_error_message());
    srvx_client_close(client);
    return status < 0 ? 1 : status;
}

#ifdef _WIN32
static char *to_utf8(const wchar_t *input) {
    int bytes = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, input, -1, NULL, 0, NULL, NULL);
    char *str = bytes ? malloc((size_t)bytes) : NULL;
    if (str && !WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, input, -1, str, bytes, NULL, NULL)) {
        free(str);
        return NULL;
    }
    return str;
}

int wmain(int argc, wchar_t **wide) {
    char **argv = calloc((size_t)argc + 1, sizeof *argv);
    if (!argv) return 1;
    const wchar_t *env = _wgetenv(L"SRVX_ENDPOINT");
    char *endpoint = env ? to_utf8(env) : NULL;
    int status = 1;
    if (env && !endpoint) goto done;
    for (int i = 0; i < argc; ++i) {
        argv[i] = to_utf8(wide[i]);
        if (!argv[i]) goto done;
    }
    UINT original = GetConsoleOutputCP();
    if (original && _isatty(_fileno(stdout))) SetConsoleOutputCP(CP_UTF8);
    _setmode(_fileno(stdout), _O_BINARY);
    status = run(argc, argv, endpoint);
    fflush(stdout);
    if (original && original != CP_UTF8 && _isatty(_fileno(stdout))) SetConsoleOutputCP(original);
done:
    for (int i = 0; i < argc; ++i) free(argv[i]);
    free(argv);
    free(endpoint);
    return status;
}
#else
int main(int argc, char **argv) {
    return run(argc, argv, getenv("SRVX_ENDPOINT"));
}
#endif
