"""Read the actual grayscale checkout QR pixels with the local zbar library."""

from ctypes import CDLL, c_char_p, c_int, c_uint, c_ulong, c_void_p
import sys


def read_qr(pixels, expected_length=44):
    width = 240
    if len(pixels) != width * width:
        raise ValueError("unexpected checkout QR dimensions")
    zbar = CDLL("libzbar.so.0")
    ptr = c_void_p

    def bind(name, result, *args):
        fn = getattr(zbar, "zbar_" + name)
        fn.argtypes = args
        fn.restype = result
        return fn

    create_image = bind("image_create", ptr)
    create_scanner = bind("image_scanner_create", ptr)
    destroy_image = bind("image_destroy", None, ptr)
    destroy_scanner = bind("image_scanner_destroy", None, ptr)
    set_format = bind("image_set_format", None, ptr, c_ulong)
    set_size = bind("image_set_size", None, ptr, c_uint, c_uint)
    set_data = bind("image_set_data", None, ptr, c_char_p, c_ulong, ptr)
    scan = bind("scan_image", c_int, ptr, ptr)
    first = bind("image_first_symbol", ptr, ptr)
    kind = bind("symbol_get_type", c_int, ptr)
    data = bind("symbol_get_data", c_char_p, ptr)
    length = bind("symbol_get_data_length", c_uint, ptr)

    image, scanner = create_image(), create_scanner()
    if not image or not scanner:
        raise RuntimeError("decoder initialization failed")
    try:
        set_format(image, int.from_bytes(b"Y800", "little"))
        set_size(image, width, width)
        set_data(image, pixels, len(pixels), None)
        if scan(scanner, image) != 1:
            raise ValueError("expected one symbol")
        symbol = first(image)
        if not symbol or kind(symbol) != 64 or length(symbol) != expected_length:
            raise ValueError("unexpected QR payload")
        return data(symbol).decode("ascii")
    finally:
        destroy_image(image)
        destroy_scanner(scanner)


if __name__ == "__main__":
    print(read_qr(sys.stdin.buffer.read(240 * 240 + 1), int(sys.argv[1]) if len(sys.argv) == 2 else 44))
