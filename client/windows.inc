/* Windows transport. Included in srvxc.c and the generated single-file build. */
static int win_error(DWORD code) {
    if (code == ERROR_BROKEN_PIPE || code == ERROR_NO_DATA || code == ERROR_PIPE_NOT_CONNECTED)
        return fail("CLOSED", "the connection was closed");
    char message[128];
    snprintf(message, sizeof message, "Windows IPC error %lu", (unsigned long)code);
    return fail("IO", message);
}

static TOKEN_USER *process_user(HANDLE process) {
    HANDLE token;
    if (!OpenProcessToken(process, TOKEN_QUERY, &token)) return NULL;
    DWORD size = 0;
    GetTokenInformation(token, TokenUser, NULL, 0, &size);
    TOKEN_USER *user = size ? malloc(size) : NULL;
    if (user && !GetTokenInformation(token, TokenUser, user, size, &size)) {
        free(user);
        user = NULL;
    }
    CloseHandle(token);
    return user;
}

/* Match defaultEndpoint in local_windows.go: SID and the first 12 bytes of
   SHA-256 over the lower-case UTF-8 absolute LocalAppData/srvx path. */
static int default_pipe(char *out, size_t capacity) {
    PWSTR root = NULL;
    LPSTR sid = NULL;
    TOKEN_USER *user = process_user(GetCurrentProcess());
    BCRYPT_ALG_HANDLE algorithm = NULL;
    BCRYPT_HASH_HANDLE hash = NULL;
    unsigned char digest[32];
    WCHAR *lower = NULL;
    char *utf8 = NULL;
    int result = -1;
    if (!user || !ConvertSidToStringSidA(user->User.Sid, &sid) ||
        FAILED(SHGetKnownFolderPath(&FOLDERID_LocalAppData, 0, NULL, &root))) goto done;
    int length = LCMapStringEx(LOCALE_NAME_INVARIANT, LCMAP_LOWERCASE, root, -1, NULL, 0, NULL, NULL, 0);
    if (!length || !(lower = calloc((size_t)length, sizeof *lower)) ||
        !LCMapStringEx(LOCALE_NAME_INVARIANT, LCMAP_LOWERCASE, root, -1, lower, length, NULL, NULL, 0)) goto done;
    int bytes = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, lower, -1, NULL, 0, NULL, NULL);
    if (!bytes || !(utf8 = malloc((size_t)bytes + 5)) ||
        !WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, lower, -1, utf8, bytes, NULL, NULL)) goto done;
    memcpy(utf8 + bytes - 1, "\\srvx", 6);
    if (BCryptOpenAlgorithmProvider(&algorithm, BCRYPT_SHA256_ALGORITHM, NULL, 0) < 0 ||
        BCryptCreateHash(algorithm, &hash, NULL, 0, NULL, 0, 0) < 0 ||
        BCryptHashData(hash, (PUCHAR)utf8, (ULONG)bytes + 4, 0) < 0 ||
        BCryptFinishHash(hash, digest, sizeof digest, 0) < 0) goto done;
    int pos = snprintf(out, capacity, "\\\\.\\pipe\\srvx-%s-", sid);
    if (pos < 0 || (size_t)pos + 24 >= capacity) goto done;
    for (int i = 0; i < 12; ++i)
        snprintf(out + pos + 2*i, 3, "%02x", (unsigned)digest[i]);
    result = 0;
done:
    if (hash) BCryptDestroyHash(hash);
    if (algorithm) BCryptCloseAlgorithmProvider(algorithm, 0);
    free(utf8);
    free(lower);
    CoTaskMemFree(root);
    LocalFree(sid);
    free(user);
    return result ? fail("IO", "cannot determine the default srvxd pipe") : 0;
}

static int same_user_pipe(HANDLE pipe) {
    ULONG pid;
    if (!GetNamedPipeServerProcessId(pipe, &pid)) return 0;
    HANDLE process = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, FALSE, pid);
    if (!process) return 0;
    TOKEN_USER *server = process_user(process);
    TOKEN_USER *self = process_user(GetCurrentProcess());
    int ok = server && self && EqualSid(server->User.Sid, self->User.Sid);
    free(server);
    free(self);
    CloseHandle(process);
    return ok;
}

static int connect_pipe(const char *endpoint) {
    WCHAR name[257];
    if (!MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, endpoint, -1, name, 257) ||
        _wcsnicmp(name, L"\\\\.\\pipe\\", 9) || !name[9] || wcspbrk(name + 9, L"/\\")) {
        return fail("INVALID_ARGUMENT", "expected a local Windows named pipe");
    }
    ULONGLONG deadline = GetTickCount64() + 5000;
    HANDLE pipe;
    for (;;) {
        pipe = CreateFileW(name, GENERIC_READ | GENERIC_WRITE, 0, NULL, OPEN_EXISTING,
                           FILE_FLAG_OVERLAPPED | SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION, NULL);
        if (pipe != INVALID_HANDLE_VALUE) break;
        DWORD error = GetLastError();
        if (error != ERROR_PIPE_BUSY) return win_error(error);
        ULONGLONG now = GetTickCount64();
        if (now >= deadline) return fail("TIMEOUT", "srvxd pipe is busy");
        if (!WaitNamedPipeW(name, (DWORD)(deadline - now))) return win_error(GetLastError());
    }
    if (!same_user_pipe(pipe)) {
        CloseHandle(pipe);
        return fail("IO", "cannot verify the Windows account running srvxd");
    }
    int fd = _open_osfhandle((intptr_t)pipe, _O_BINARY | _O_RDWR | _O_NOINHERIT);
    if (fd < 0) {
        CloseHandle(pipe);
        return fail("IO", strerror(errno));
    }
    return fd;
}

static int configure_socket(int fd) {
    HANDLE pipe = (HANDLE)_get_osfhandle(fd);
    if (pipe == INVALID_HANDLE_VALUE || GetFileType(pipe) != FILE_TYPE_PIPE)
        return fail("INVALID_ARGUMENT", "expected a connected pipe descriptor");
    return 0;
}

/* Separate events let a reader and writer operate on the same channel. */
static int pipe_io(int fd, void *buffer, size_t size, int writing) {
    HANDLE pipe = (HANDLE)_get_osfhandle(fd);
    unsigned char *p = buffer;
    if (!size) return 0;
    OVERLAPPED op = {0};
    op.hEvent = CreateEventW(NULL, TRUE, FALSE, NULL);
    if (!op.hEvent) return win_error(GetLastError());
    int result = 0;
    while (size) {
        DWORD count = 0;
        BOOL ok = writing ? WriteFile(pipe, p, (DWORD)size, &count, &op)
                          : ReadFile(pipe, p, (DWORD)size, &count, &op);
        if (!ok && GetLastError() == ERROR_IO_PENDING)
            ok = GetOverlappedResult(pipe, &op, &count, TRUE);
        if (!ok || !count) {
            result = win_error(ok ? ERROR_BROKEN_PIPE : GetLastError());
            break;
        }
        p += count;
        size -= count;
    }
    CloseHandle(op.hEvent);
    return result;
}

static int read_all(int fd, void *buffer, size_t size) {
    return pipe_io(fd, buffer, size, 0);
}

static int write_all(int fd, const void *buffer, size_t size) {
    return pipe_io(fd, (void *)buffer, size, 1);
}

/* Resolve only the server of the already verified local IPC connection. */
uint32_t srvx_client_server_pid(const srvx_client *client) {
    ULONG pid = 0;
    if (!client || !GetNamedPipeServerProcessId((HANDLE)_get_osfhandle(client->fd), &pid))
        return 0;
    return (uint32_t)pid;
}
