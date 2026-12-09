// Bench-only, read-only: dump the first bytes of the SMU PM table that
// /dev/mem refuses (IO_STRICT_DEVMEM). Loads, prints, and unloads.
#include <linux/module.h>
#include <linux/io.h>
static unsigned long long addr;
module_param(addr, ullong, 0);
static int __init pmread_init(void)
{
	void *p; u8 buf[0x100];
	if (!addr) return -EINVAL;
	p = memremap(addr, sizeof(buf), MEMREMAP_WB);
	if (!p) return -ENOMEM;
	memcpy(buf, p, sizeof(buf));
	memunmap(p);
	print_hex_dump(KERN_INFO, "pmread: ", DUMP_PREFIX_OFFSET, 16, 4, buf, sizeof(buf), false);
	return -EAGAIN; /* nothing stays loaded */
}
module_init(pmread_init);
MODULE_LICENSE("GPL");
