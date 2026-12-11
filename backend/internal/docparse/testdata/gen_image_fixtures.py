# 生成图片理解（docs/design/18）用的测试文件：PPT/Excel 里的图片、只有图片的“扫描件”PDF。
# 运行：cd internal/docparse/testdata && python3 gen_image_fixtures.py
import io
import openpyxl, pptx
from openpyxl.drawing.image import Image as XLImage
from PIL import Image, ImageDraw
from pptx.util import Inches
from reportlab.lib.pagesizes import A4
from reportlab.lib.utils import ImageReader
from reportlab.pdfgen import canvas


def picture(w, h, color, fmt='PNG'):
    img = Image.new('RGB', (w, h), 'white')
    d = ImageDraw.Draw(img)
    d.rectangle([20, 20, w // 2, h // 2], outline=color, width=6)
    d.line([w // 2, h // 2, w - 20, h - 20], fill=color, width=6)
    buf = io.BytesIO()
    img.save(buf, fmt, quality=90)
    buf.seek(0)
    return buf

# PPTX：第 2 张幻灯片有一张图，第 3 张有两张（其中一张和第 2 张相同）。
p = pptx.Presentation()
s = p.slides.add_slide(p.slide_layouts[5]); s.shapes.title.text = '总体架构'
s = p.slides.add_slide(p.slide_layouts[5]); s.shapes.title.text = '网络拓扑'
pic = s.shapes.add_picture(picture(400, 300, 'blue'), Inches(1), Inches(2))
pic._element.nvPicPr.cNvPr.set('descr', '拓扑图')  # 替代文字
s = p.slides.add_slide(p.slide_layouts[5]); s.shapes.title.text = '附录'
s.shapes.add_picture(picture(400, 300, 'blue'), Inches(1), Inches(2))
s.shapes.add_picture(picture(300, 200, 'red'), Inches(5), Inches(2))
p.save('images.pptx')

# XLSX：容量表 B3 单元格贴了一张监控截图。
wb = openpyxl.Workbook(); ws = wb.active; ws.title = '容量表'
ws.append(['主机', 'CPU'])
ws.append(['web001', 4])
ws.add_image(XLImage(picture(320, 200, 'green')), 'B3')
wb.save('images.xlsx')

# PDF：第 1 页只有一张 JPEG（扫描件），第 2 页有文字和一张 PNG。
c = canvas.Canvas('scanned.pdf', pagesize=A4)
c.drawImage(ImageReader(picture(600, 800, 'black', 'JPEG')), 40, 40, 515, 760)
c.showPage()
c.setFont('Helvetica', 14); c.drawString(72, 780, 'Inspection record: disk usage normal.')
c.drawImage(ImageReader(picture(300, 200, 'purple')), 72, 500, 300, 200)
c.showPage()
c.save()
