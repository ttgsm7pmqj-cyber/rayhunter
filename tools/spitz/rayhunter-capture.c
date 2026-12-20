/* Manual LTE DIAG capture for the verified GL-X3000NR USB port. */
#define _DEFAULT_SOURCE
#define _DARWIN_C_SOURCE
#define _POSIX_C_SOURCE 200809L

#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <limits.h>
#include <poll.h>
#include <signal.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/ioctl.h>
#include <sys/stat.h>
#include <termios.h>
#include <time.h>
#include <unistd.h>

#if defined(__linux__)
#include <sys/sysmacros.h>
#elif !defined(RAYHUNTER_CAPTURE_TEST)
#error The device preflight requires Linux
#endif

enum {
    DIAG_VERSION = 0x00,
    DIAG_LOG = 0x10,
    DIAG_LOG_CONFIG = 0x73,
    DIAG_MULTI_RADIO = 0x98,
    MULTI_RADIO_HEADER = 8,
    LOG_SET_MASK = 3,
    LOG_GET_MASK = 4,
    LTE_EQUIPMENT = 11,
    MASK_BITS = 4096,
    FRAME_BYTES = 16384,
    COMMAND_MS = 2000,
    COMMAND_BYTES = 1024 * 1024,
    CAPTURE_BYTES = 8 * 1024 * 1024,
    CAPTURE_INPUT_BYTES = 64 * 1024 * 1024,
    CAPTURE_SECONDS = 300
};

static const uint16_t lte_codes[] = {0xb0c0, 0xb0e2, 0xb0e3, 0xb0ec, 0xb0ed};

struct mask {
    uint32_t bits;
    uint8_t data[MASK_BITS / 8];
};

struct serial {
    int fd;
    uint8_t input[4096];
    size_t cursor, available;
    uint8_t frame[FRAME_BYTES + 2];
    size_t frame_len;
    bool escape, invalid;
    uint64_t received, bad_frames;
    uint8_t reply_header[20];
    size_t reply_length;
};

struct tty {
    const char *path;
    struct stat device;
    struct stat mhi;
    bool has_mhi;
    bool exclusive;
    bool configure_attempted;
    bool have_active_state;
    struct termios original, active;
};

struct capture {
    uint64_t count[sizeof(lte_codes) / sizeof(lte_codes[0])];
    uint64_t bytes, bad_frames, other_frames, bad_logs;
    const char *stop;
    bool clean_file;
};

static volatile sig_atomic_t interrupted;

static void remember_signal(int signo)
{
    if (!interrupted)
        interrupted = signo;
}

static int signal_setup(void)
{
    struct sigaction action = {0};
    const int signals[] = {SIGHUP, SIGINT, SIGQUIT, SIGTERM, SIGXFSZ};
    action.sa_handler = remember_signal;
    sigemptyset(&action.sa_mask);
    for (size_t i = 0; i < sizeof(signals) / sizeof(signals[0]); i++) {
        if (sigaction(signals[i], &action, NULL) < 0)
            return -1;
    }
    action.sa_handler = SIG_IGN;
    return sigaction(SIGPIPE, &action, NULL);
}

static int fail_with(int error)
{
    errno = error;
    return -1;
}

static int64_t now_ms(void)
{
    struct timespec now;
    if (clock_gettime(CLOCK_MONOTONIC, &now) < 0)
        return -1;
    return (int64_t)now.tv_sec * 1000 + now.tv_nsec / 1000000;
}

static int wait_ready(int fd, short events, int64_t until, bool cleanup)
{
    struct pollfd poll_fd = {.fd = fd, .events = events};
    for (;;) {
        int64_t now = now_ms();
        if (!cleanup && interrupted)
            return fail_with(EINTR);
        if (now < 0)
            return -1;
        if (now >= until)
            return fail_with(ETIMEDOUT);
        int ready = poll(&poll_fd, 1, (int)(until - now));
        if (ready < 0 && errno != EINTR)
            return -1;
        if (ready > 0) {
            if (poll_fd.revents & (POLLERR | POLLNVAL | POLLHUP))
                return fail_with(EIO);
            if (poll_fd.revents & events)
                return 0;
        }
    }
}

static uint16_t little16(const uint8_t *bytes)
{
    return (uint16_t)(bytes[0] | (uint16_t)bytes[1] << 8);
}

static uint32_t little32(const uint8_t *bytes)
{
    return little16(bytes) | (uint32_t)little16(bytes + 2) << 16;
}

static void put32(uint8_t *bytes, uint32_t value)
{
    for (unsigned i = 0; i < 4; i++)
        bytes[i] = (uint8_t)(value >> (i * 8));
}

static uint16_t frame_crc(const uint8_t *bytes, size_t size)
{
    uint16_t crc = 0xffff;
    for (size_t i = 0; i < size; i++) {
        crc ^= bytes[i];
        for (unsigned bit = 0; bit < 8; bit++)
            crc = (uint16_t)((crc >> 1) ^ ((crc & 1) ? 0x8408 : 0));
    }
    return (uint16_t)(crc ^ 0xffff);
}

static size_t encode_frame(uint8_t *out, const uint8_t *payload, size_t size)
{
    uint16_t crc = frame_crc(payload, size);
    size_t used = 0;
    for (size_t i = 0; i < size + 2; i++) {
        uint8_t byte = i < size ? payload[i] : (uint8_t)(crc >> (8 * (i - size)));
        if (byte == 0x7d || byte == 0x7e) {
            out[used++] = 0x7d;
            byte ^= 0x20;
        }
        out[used++] = byte;
    }
    out[used++] = 0x7e;
    return used;
}

/* Classic Qualcomm HDLC, matching lib/src/hdlc.rs. */
static bool consume_byte(struct serial *serial, uint8_t byte, size_t *size)
{
    if (byte == 0x7e) {
        size_t length = serial->frame_len;
        bool valid = !serial->invalid && !serial->escape && length >= 3 &&
            frame_crc(serial->frame, length - 2) == little16(serial->frame + length - 2);
        if (!valid && (length || serial->invalid || serial->escape))
            serial->bad_frames++;
        serial->frame_len = 0;
        serial->escape = false;
        serial->invalid = false;
        if (valid)
            *size = length - 2;
        return valid;
    }
    if (serial->invalid)
        return false;
    if (serial->escape) {
        serial->escape = false;
        if (byte != 0x5d && byte != 0x5e) {
            serial->invalid = true;
            return false;
        }
        byte ^= 0x20;
    } else if (byte == 0x7d) {
        serial->escape = true;
        return false;
    }
    if (serial->frame_len == sizeof(serial->frame))
        serial->invalid = true;
    else
        serial->frame[serial->frame_len++] = byte;
    return false;
}

static int read_frame(struct serial *serial, size_t *size, int64_t until,
                      uint64_t ceiling, bool cleanup)
{
    for (;;) {
        if (!cleanup && interrupted)
            return fail_with(EINTR);
        int64_t now = now_ms();
        if (now < 0)
            return -1;
        if (now >= until)
            return fail_with(ETIMEDOUT);
        while (serial->cursor < serial->available) {
            if (consume_byte(serial, serial->input[serial->cursor++], size))
                return 0;
        }
        if (serial->received >= ceiling)
            return fail_with(EFBIG);
        if (wait_ready(serial->fd, POLLIN, until, cleanup) < 0)
            return -1;
        uint64_t remain = ceiling - serial->received;
        size_t limit = remain < sizeof(serial->input) ? (size_t)remain : sizeof(serial->input);
        ssize_t length = read(serial->fd, serial->input, limit);
        if (length < 0 && (errno == EINTR || errno == EAGAIN))
            continue;
        if (length <= 0)
            return length == 0 ? fail_with(EIO) : -1;
        serial->received += (uint64_t)length;
        serial->cursor = 0;
        serial->available = (size_t)length;
    }
}

static int send_request(int fd, const uint8_t *payload, size_t size, int64_t until,
                        bool cleanup)
{
    uint8_t wire[2 * (16 + MASK_BITS / 8 + 2) + 1];
    size_t length = encode_frame(wire, payload, size);
    size_t sent = 0;
    while (sent < length) {
        /* Complete an in-flight request where possible, then let cleanup verify it. */
        if (wait_ready(fd, POLLOUT, until, cleanup || sent != 0) < 0)
            return -1;
        if (!cleanup && !sent && interrupted)
            return fail_with(EINTR);
        ssize_t written = write(fd, wire + sent, length - sent);
        if (written < 0 && (errno == EAGAIN || errno == EINTR))
            continue;
        if (written <= 0)
            return written == 0 ? fail_with(EIO) : -1;
        sent += (size_t)written;
    }
    return 0;
}

/* LOG_CONFIG layout follows ModemManager libqcdm's DMCmdLogConfig/Rsp. */
static int exchange(struct serial *serial, const uint8_t *request, size_t length,
                    uint32_t operation, size_t *reply, bool cleanup)
{
    serial->reply_length = 0;
    int64_t now = now_ms();
    if (now < 0)
        return -1;
    int64_t deadline = now + COMMAND_MS;
    uint64_t ceiling = serial->received + COMMAND_BYTES;
    if (send_request(serial->fd, request, length, deadline, cleanup) < 0)
        return -1;
    while (read_frame(serial, reply, deadline, ceiling, cleanup) == 0) {
        const uint8_t *packet = serial->frame;
        if (packet[0] >= 0x13 && packet[0] <= 0x18) {
            if (*reply == 1 || (packet[1] == request[0] &&
                (*reply < 9 || request[0] == DIAG_VERSION || little32(packet + 5) == operation))) {
                serial->reply_header[0] = packet[0];
                serial->reply_length = *reply;
                return fail_with(EPROTO);
            }
            continue;
        }
        if (packet[0] != request[0])
            continue;
        if (request[0] == DIAG_VERSION) {
            if (*reply == 55)
                return 0;
            if (*reply == 1)  /* A serial echo cannot establish version access. */
                continue;
            return fail_with(EPROTO);
        }
        size_t header_length = *reply < sizeof(serial->reply_header) ? *reply : sizeof(serial->reply_header);
        memcpy(serial->reply_header, packet, header_length);
        serial->reply_length = *reply;
        if (*reply < 8 || packet[1] || packet[2] || packet[3])
            return fail_with(EPROTO);
        if (little32(packet + 4) != operation)
            continue;
        if (*reply < 12 || little32(packet + 8) != 0)
            return fail_with(EPROTO);
        return 0;
    }
    return -1;
}

static size_t mask_bytes(uint32_t bits)
{
    return (bits + 7) / 8;
}

static bool same_mask(const struct mask *left, const struct mask *right)
{
    return left->bits == right->bits && !memcmp(left->data, right->data, mask_bytes(left->bits));
}

static bool parse_mask(const uint8_t *reply, size_t length, struct mask *mask)
{
    if (length < 20 || little32(reply + 12) != LTE_EQUIPMENT)
        return false;
    uint32_t bits = little32(reply + 16);
    if (!bits || bits > MASK_BITS || length != 20 + mask_bytes(bits))
        return false;
    mask->bits = bits;
    memcpy(mask->data, reply + 20, mask_bytes(bits));
    return true;
}

static int invalid_mask_reply(const struct serial *serial, int error)
{
    size_t length = serial->reply_length;
    const uint8_t *header = serial->reply_header;
    if (!length)
        return fail_with(error);
    fprintf(stderr, "lte_config_reply opcode=0x%02x payload_bytes=%zu", header[0], length);
    if (header[0] == DIAG_LOG_CONFIG) {
        if (length >= 8)
            fprintf(stderr, " op=%" PRIu32, little32(header + 4));
        if (length >= 12)
            fprintf(stderr, " status=%" PRIu32, little32(header + 8));
        if (length >= 16)
            fprintf(stderr, " equipment=%" PRIu32, little32(header + 12));
        if (length >= 20)
            fprintf(stderr, " mask_bits=%" PRIu32, little32(header + 16));
    }
    fputc('\n', stderr);
    return fail_with(error);
}

static int get_mask(struct serial *serial, struct mask *mask, bool cleanup)
{
    /* Qualcomm diag_log_config_get_req_t ends at the equipment ID. */
    uint8_t request[12] = {DIAG_LOG_CONFIG};
    put32(request + 4, LOG_GET_MASK);
    put32(request + 8, LTE_EQUIPMENT);
    size_t reply;
    if (exchange(serial, request, sizeof(request), LOG_GET_MASK, &reply, cleanup) < 0)
        return invalid_mask_reply(serial, errno);
    return parse_mask(serial->frame, reply, mask) ? 0 : invalid_mask_reply(serial, EPROTO);
}

static int set_mask(struct serial *serial, const struct mask *mask, bool cleanup)
{
    uint8_t request[16 + MASK_BITS / 8] = {DIAG_LOG_CONFIG};
    put32(request + 4, LOG_SET_MASK);
    put32(request + 8, LTE_EQUIPMENT);
    put32(request + 12, mask->bits);
    size_t bytes = mask_bytes(mask->bits);
    memcpy(request + 16, mask->data, bytes);
    size_t reply;
    /* Check a documented mask-bearing ACK or the short status-only ACK. */
    if (exchange(serial, request, 16 + bytes, LOG_SET_MASK, &reply, cleanup) < 0)
        return invalid_mask_reply(serial, errno);
    struct mask echoed;
    return reply == 12 || (parse_mask(serial->frame, reply, &echoed) && same_mask(mask, &echoed))
        ? 0 : invalid_mask_reply(serial, EPROTO);
}

static unsigned enabled_bits(const struct mask *mask)
{
    unsigned enabled = 0;
    for (uint32_t bit = 0; bit < mask->bits; bit++)
        enabled += (mask->data[bit / 8] >> (bit % 8)) & 1;
    return enabled;
}

static int target_mask(const struct mask *original, struct mask *target, unsigned *added)
{
    *target = *original;
    *added = 0;
    for (size_t i = 0; i < sizeof(lte_codes) / sizeof(lte_codes[0]); i++) {
        unsigned bit = lte_codes[i] & 0x0fff;
        if (bit >= target->bits)
            return fail_with(EPROTO);
        uint8_t value = (uint8_t)(1u << (bit % 8));
        if (!(target->data[bit / 8] & value)) {
            target->data[bit / 8] |= value;
            (*added)++;
        }
    }
    return 0;
}

static bool same_device(const struct stat *left, const struct stat *right)
{
    return S_ISCHR(left->st_mode) && S_ISCHR(right->st_mode) &&
        left->st_rdev == right->st_rdev && left->st_dev == right->st_dev &&
        left->st_ino == right->st_ino;
}

#ifndef RAYHUNTER_CAPTURE_TEST
static bool read_attribute(const char *directory, const char *attribute, const char *expected)
{
    char path[PATH_MAX], bytes[32];
    int length = snprintf(path, sizeof(path), "%s/%s", directory, attribute);
    if (length < 0 || (size_t)length >= sizeof(path))
        return false;
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0)
        return false;
    ssize_t count = read(fd, bytes, sizeof(bytes));
    close(fd);
    size_t expected_length = strlen(expected);
    return count == (ssize_t)expected_length + 1 && bytes[expected_length] == '\n' &&
        !memcmp(bytes, expected, expected_length);
}

static bool parent_path(char *path)
{
    char *last = strrchr(path, '/');
    if (!last || last == path)
        return false;
    *last = '\0';
    return true;
}
#endif

static int verify_device(struct tty *tty)
{
#ifdef RAYHUNTER_CAPTURE_TEST
    const char *path = getenv("RAYHUNTER_CAPTURE_TEST_PTY");
    if (!path || (strncmp(path, "/dev/pts/", 9) && strncmp(path, "/dev/ttys", 9)))
        return fail_with(ENODEV);
    tty->path = path;
#else
    const char *class_path = "/sys/class/tty/ttyUSB0";
    char interface[PATH_MAX], usb[PATH_MAX];
    tty->path = "/dev/ttyUSB0";
    if (geteuid() != 0)
        return fail_with(EACCES);
    if (!realpath("/sys/class/tty/ttyUSB0/device", interface) || !parent_path(interface) ||
        !read_attribute(interface, "bInterfaceNumber", "00"))
        return fail_with(ENODEV);
    strcpy(usb, interface);
    if (!parent_path(usb) || !read_attribute(usb, "idVendor", "2c7c") ||
        !read_attribute(usb, "idProduct", "0801") || !read_attribute(class_path, "dev", "188:0"))
        return fail_with(ENODEV);
    if (lstat("/dev/mhi_DIAG", &tty->mhi) == 0) {
        if (!S_ISCHR(tty->mhi.st_mode))
            return fail_with(ENODEV);
        tty->has_mhi = true;
    } else if (errno != ENOENT) {
        return -1;
    }
#endif
    if (lstat(tty->path, &tty->device) < 0)
        return -1;
    if (!S_ISCHR(tty->device.st_mode))
        return fail_with(ENODEV);
#ifndef RAYHUNTER_CAPTURE_TEST
    if (major(tty->device.st_rdev) != 188 || minor(tty->device.st_rdev) != 0)
        return fail_with(ENODEV);
#endif
    return 0;
}

#ifndef RAYHUNTER_CAPTURE_TEST
static bool numeric_entry(const char *name)
{
    return name[0] && strspn(name, "0123456789") == strlen(name);
}

static struct dirent *next_entry(DIR *dir)
{
    errno = 0;
    return readdir(dir);
}

static int scan_fds(int proc, const char *pid, const struct tty *tty, uint64_t *count)
{
    char name[32];
    int length = snprintf(name, sizeof(name), "%s/fd", pid);
    if (length < 0 || (size_t)length >= sizeof(name))
        return fail_with(EOVERFLOW);
    int handle = openat(proc, name, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (handle < 0)
        return errno == ENOENT || errno == ESRCH ? 0 : -1;
    DIR *directory = fdopendir(handle);
    if (!directory) {
        int error = errno;
        close(handle);
        return fail_with(error);
    }
    struct dirent *entry;
    int error = 0;
    while ((entry = next_entry(directory))) {
        if (!numeric_entry(entry->d_name))
            continue;
        if (++*count > 32768) {
            error = EOVERFLOW;
            break;
        }
        struct stat device;
        if (fstatat(handle, entry->d_name, &device, 0) < 0) {
            if (errno == ENOENT || errno == ESRCH)
                continue;
            error = errno;
            break;
        }
        if (S_ISCHR(device.st_mode) && (device.st_rdev == tty->device.st_rdev ||
            (tty->has_mhi && device.st_rdev == tty->mhi.st_rdev))) {
            error = EBUSY;
            break;
        }
    }
    if (!error)
        error = errno;
    closedir(directory);
    return error ? fail_with(error) : 0;
}
#endif

static int confirm_idle(const struct tty *tty)
{
#ifdef RAYHUNTER_CAPTURE_TEST
    (void)tty;
    return 0;
#else
    DIR *processes = opendir("/proc");
    if (!processes)
        return -1;
    char self[32];
    snprintf(self, sizeof(self), "%ld", (long)getpid());
    struct dirent *entry;
    uint64_t count = 0;
    int error = 0;
    while ((entry = next_entry(processes))) {
        if (!numeric_entry(entry->d_name) || !strcmp(entry->d_name, self))
            continue;
        if (scan_fds(dirfd(processes), entry->d_name, tty, &count) < 0) {
            error = errno;
            break;
        }
    }
    if (!error)
        error = errno;
    closedir(processes);
    return error ? fail_with(error) : 0;
#endif
}

static bool same_termios(const struct termios *left, const struct termios *right)
{
    tcflag_t local_difference = left->c_lflag ^ right->c_lflag;
#if defined(RAYHUNTER_CAPTURE_TEST) && defined(__APPLE__)
    /* Darwin sets PENDIN itself when a PTY returns to canonical input. */
    local_difference &= ~PENDIN;
#endif
    return left->c_iflag == right->c_iflag && left->c_oflag == right->c_oflag &&
        left->c_cflag == right->c_cflag && local_difference == 0 &&
        cfgetispeed(left) == cfgetispeed(right) && cfgetospeed(left) == cfgetospeed(right) &&
        !memcmp(left->c_cc, right->c_cc, sizeof(left->c_cc));
}

static int prepare_tty(struct tty *tty, struct serial *serial)
{
    if (verify_device(tty) < 0 || confirm_idle(tty) < 0)
        return -1;
    serial->fd = open(tty->path, O_RDWR | O_NONBLOCK | O_NOCTTY | O_CLOEXEC | O_NOFOLLOW);
    if (serial->fd < 0)
        return -1;
    struct stat opened;
    struct tty current = {0};
    if (fstat(serial->fd, &opened) < 0 || verify_device(&current) < 0)
        return -1;
    if (!same_device(&opened, &tty->device) || !same_device(&opened, &current.device))
        return fail_with(ENODEV);
    if (flock(serial->fd, LOCK_EX | LOCK_NB) < 0)
        return -1;
#ifdef TIOCGEXCL
    int already_exclusive = 0;
    if (ioctl(serial->fd, TIOCGEXCL, &already_exclusive) < 0)
        return -1;
    if (already_exclusive)
        return fail_with(EBUSY);
#endif
    if (ioctl(serial->fd, TIOCEXCL) < 0)
        return -1;
    tty->exclusive = true;
    if (confirm_idle(tty) < 0 || tcgetattr(serial->fd, &tty->original) < 0)
        return -1;
    if (interrupted)
        return fail_with(EINTR);
    struct termios raw = tty->original;
    cfmakeraw(&raw);
    raw.c_iflag &= ~(IXOFF | IXANY);
#ifdef CRTSCTS
    raw.c_cflag &= ~CRTSCTS;
#endif
    raw.c_cc[VMIN] = 0;
    raw.c_cc[VTIME] = 0;
    tty->configure_attempted = true;
    if (tcsetattr(serial->fd, TCSANOW, &raw) < 0)
        return -1;
    if (tcgetattr(serial->fd, &tty->active) < 0)
        return -1;
    tty->have_active_state = true;
    if (!same_termios(&raw, &tty->active))
        return fail_with(EPROTO);
    return 0;
}

static const char *release_tty(struct tty *tty, struct serial *serial)
{
    const char *state = "untouched";
    if (serial->fd < 0)
        return state;
    struct termios current = {0};
    if (tty->configure_attempted) {
        if (tcgetattr(serial->fd, &current) < 0) {
            state = "unconfirmed";
        } else if (same_termios(&tty->original, &current)) {
            state = "verified_original";
        } else if (tty->have_active_state && !same_termios(&tty->active, &current)) {
            state = "diverged";
        } else {
            memset(&current, 0, sizeof(current));
            if (tcsetattr(serial->fd, TCSANOW, &tty->original) == 0 &&
                tcgetattr(serial->fd, &current) == 0 && same_termios(&tty->original, &current))
                state = "verified_original";
            else
                state = "unconfirmed";
        }
    }
    if (tty->exclusive && ioctl(serial->fd, TIOCNXCL) < 0)
        state = "unconfirmed";
    if (close(serial->fd) < 0)
        state = "unconfirmed";
    return state;
}

/* The fork's Message::Log and LTE RRC variants define these envelope sizes. */
static int log_index(const uint8_t *packet, size_t size)
{
    if (packet[0] != DIAG_LOG)
        return -1;
    if (size < 16)
        return -2;
    uint16_t code = little16(packet + 6);
    size_t index = 0;
    while (index < sizeof(lte_codes) / sizeof(lte_codes[0]) && lte_codes[index] != code)
        index++;
    if (index == sizeof(lte_codes) / sizeof(lte_codes[0]))
        return -1;
    uint16_t length = little16(packet + 2);
    if (length != little16(packet + 4) || size != (size_t)length + 4)
        return -2;
    if (index != 0) {
        /* Four log header bytes, then at least two LTE NAS header octets. */
        return size >= 22 ? (int)index : -2;
    }
    if (size < 17)
        return -2;
    unsigned version = packet[16];
    size_t header = version < 5 ? 29 : version < 8 ? 33 : version < 25 ? 35 : 37;
    return size > header && size - header == little16(packet + header - 2) ? 0 : -2;
}

static int save_frame(int fd, const uint8_t *packet, size_t size, struct capture *result)
{
    uint8_t framed[2 * (FRAME_BYTES + 2) + 1];
    size_t length = encode_frame(framed, packet, size);
    if (length > CAPTURE_BYTES - result->bytes)
        return 1;
    size_t done = 0;
    while (done < length) {
        ssize_t written = write(fd, framed + done, length - done);
        if (written < 0 && errno == EINTR)
            continue;
        if (written <= 0) {
            int error = written == 0 ? EIO : errno;
            if (done && ftruncate(fd, (off_t)result->bytes) < 0)
                result->clean_file = false;
            return fail_with(error);
        }
        done += (size_t)written;
    }
    result->bytes += length;
    return 0;
}

static int stream_capture(struct serial *serial, int output, unsigned seconds, struct capture *result)
{
    const uint64_t initial_bad = serial->bad_frames;
    const uint64_t ceiling = serial->received + CAPTURE_INPUT_BYTES;
    int64_t start = now_ms();
    if (start < 0)
        return -1;
    int64_t until = start + (int64_t)seconds * 1000;
    size_t size;
    int error;
    for (;;) {
        if (read_frame(serial, &size, until, ceiling, false) < 0) {
            error = errno;
            result->stop = error == ETIMEDOUT ? "duration" : error == EFBIG ? "input_limit" :
                error == EINTR ? "signal" : "read_error";
            break;
        }
        /* read_frame verified the outer CRC. The RM520N can wrap one DIAG
         * packet without an inner CRC. Reframe only validated LTE logs. */
        const uint8_t *packet = serial->frame;
        if (packet[0] == DIAG_MULTI_RADIO) {
            if (size <= MULTI_RADIO_HEADER) {
                result->bad_logs++;
                continue;
            }
            packet += MULTI_RADIO_HEADER;
            size -= MULTI_RADIO_HEADER;
        }
        int index = log_index(packet, size);
        if (index == -1) {
            result->other_frames++;
        } else if (index == -2) {
            result->bad_logs++;
        } else {
            int saved = save_frame(output, packet, size, result);
            if (saved > 0) {
                result->stop = "byte_limit";
                error = 0;
                break;
            }
            if (saved < 0) {
                error = errno;
                result->stop = "write_error";
                break;
            }
            result->count[index]++;
        }
    }
    result->bad_frames = serial->bad_frames - initial_bad;
    if (!strcmp(result->stop, "duration") || !strcmp(result->stop, "input_limit") ||
        !strcmp(result->stop, "byte_limit"))
        return 0;
    return fail_with(error);
}

static const char *restore_mask(struct serial *serial, const struct tty *tty,
                                const struct mask *original, const struct mask *target,
                                bool may_have_set)
{
    struct mask current;
    if (confirm_idle(tty) < 0)
        return errno == EBUSY ? "diverged" : "unconfirmed";
    if (get_mask(serial, &current, true) < 0)
        return "unconfirmed";
    if (same_mask(original, &current))
        return "verified_original";
    if (!may_have_set || !same_mask(target, &current))
        return "diverged";
    /* Verification remains necessary if the restore command loses its ACK. */
    (void)set_mask(serial, original, true);
    if (get_mask(serial, &current, true) < 0)
        return "unconfirmed";
    return same_mask(original, &current) ? "verified_original" : "unconfirmed";
}

static void print_capture(const struct capture *result)
{
    uint64_t total = 0;
    for (size_t i = 0; i < sizeof(lte_codes) / sizeof(lte_codes[0]); i++)
        total += result->count[i];
    printf("stop=%s frames=%" PRIu64 " bytes=%" PRIu64 " bad_frames=%" PRIu64
           " bad_logs=%" PRIu64 " other_frames=%" PRIu64
           " rrc=%" PRIu64 " esm_in=%" PRIu64 " esm_out=%" PRIu64
           " emm_in=%" PRIu64 " emm_out=%" PRIu64 "\n",
           result->stop, total, result->bytes, result->bad_frames,
           result->bad_logs, result->other_frames, result->count[0], result->count[1],
           result->count[2], result->count[3], result->count[4]);
}

int main(int argc, char **argv)
{
    bool status = argc == 2 && !strcmp(argv[1], "--status");
    unsigned seconds = 0;
    if (argc == 4 && !strcmp(argv[1], "--capture")) {
        char *end;
        errno = 0;
        unsigned long parsed = strtoul(argv[2], &end, 10);
        if (!errno && end != argv[2] && !*end && parsed > 0 && parsed <= CAPTURE_SECONDS)
            seconds = (unsigned)parsed;
    }
    if (!status && !seconds) {
        fputs("Usage: rayhunter-capture --status | --capture SECONDS FILE (1-300 seconds)\n", stderr);
        return 2;
    }

    struct serial serial = {.fd = -1};
    struct tty tty = {0};
    struct mask original = {0}, target = {0}, current = {0};
    struct capture result = {.stop = "preflight", .clean_file = true};
    const uint8_t version = DIAG_VERSION;
    bool verify_at_stop = false, may_have_set = false;
    unsigned added = 0;
    int error = 0, output = -1;
    size_t ignored_reply;
    const char *stage = "signals", *mask_state = "untouched";

    if (signal_setup() < 0)
        goto failed;
    stage = "usb_tty";
    if (prepare_tty(&tty, &serial) < 0)
        goto failed;
    stage = "version";
    if (exchange(&serial, &version, 1, 0, &ignored_reply, false) < 0)
        goto failed;
    stage = "read_lte_mask";
    if (get_mask(&serial, &original, false) < 0)
        goto failed;
    printf("version=verified lte_mask_bits=%u lte_mask_enabled_bits=%u\n",
           original.bits, enabled_bits(&original));
    if (status)
        goto finish;
    stage = "target_lte_mask";
    if (target_mask(&original, &target, &added) < 0)
        goto failed;
    stage = "output";
    umask(077);
    output = open(argv[3], O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0600);
    if (output < 0)
        goto failed;
    if (fchmod(output, 0600) < 0)
        goto failed;
    stage = "recheck_lte_mask";
    if (confirm_idle(&tty) < 0 || get_mask(&serial, &current, false) < 0)
        goto failed;
    if (!same_mask(&original, &current)) {
        mask_state = "diverged";
        errno = EBUSY;
        goto failed;
    }
    verify_at_stop = true;
    if (added) {
        stage = "set_lte_mask";
        may_have_set = true;
        if (set_mask(&serial, &target, false) < 0)
            goto failed;
        stage = "verify_lte_mask";
        if (get_mask(&serial, &current, false) < 0)
            goto failed;
        if (!same_mask(&target, &current)) {
            errno = EPROTO;
            goto failed;
        }
    }
    printf("capture_mask=verified bits_added=%u\n", added);
    stage = "capture";
    if (stream_capture(&serial, output, seconds, &result) < 0)
        goto failed;
    goto finish;

failed:
    error = errno;
    fprintf(stderr, "%s: %s\n", stage, strerror(error));
finish:
    if (verify_at_stop)
        mask_state = restore_mask(&serial, &tty, &original, &target, may_have_set);
    const char *tty_state = release_tty(&tty, &serial);
    if (output >= 0) {
        if (fsync(output) < 0)
            result.clean_file = false;
        if (close(output) < 0)
            result.clean_file = false;
        print_capture(&result);
    }
    printf("mask=%s termios=%s file=%s\n", mask_state, tty_state,
           output < 0 ? "none" : result.clean_file ? "valid_prefix" : "unconfirmed");
    if (interrupted)
        return 128 + interrupted;
    if (error || !result.clean_file || !strcmp(mask_state, "unconfirmed") ||
        !strcmp(mask_state, "diverged") || !strcmp(tty_state, "unconfirmed") ||
        !strcmp(tty_state, "diverged"))
        return 1;
    return 0;
}
